"""Race and crash boundaries with an actual temporary Vault and receipts database."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import sqlite3
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import worker


class PowerLoss(BaseException):
    """An abrupt exit bypasses the worker's normal recovery handler."""


class Notes(unittest.TestCase):
    def setUp(self):
        folder = TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name) / "vault"
        self.root.mkdir()
        self.path = self.root / "song.md"
        self.db = Path(folder.name) / "receipts.db"
        self.grant = dict(instance_ref="inst-work", identity="writer", actions=worker.ACTIONS.copy())
        self.config = dict(vault=self.root, receipts=self.db, allowed_callers=[self.grant])
        self.create = self.request("create_note", "make", path="song.md", markdown="# A\nfirst\n")
        self.note = self.call(self.create)
        self.update = self.request("update_note", "append", ref=self.note["ref"],
                                   expected_revision=self.note["revision"],
                                   edit=dict(op="append", markdown="unique-line\n"))

    def request(self, handler, key, **kwargs):
        return dict(handler=handler, context=dict(instance_ref="inst-work", access_identity="writer",
                                                idempotency_key=key), input=kwargs)

    def call(self, frame):
        return worker.execute(self.config, frame)

    def read(self):
        return self.call(self.request("read_note", "read", ref=self.note["ref"]))["markdown"]

    def assert_clean(self):
        self.assertEqual(self.path.stat().st_nlink, 1)
        self.assertFalse(list(self.root.glob(".loom-write-*")))
        conn = sqlite3.connect(self.db)
        try:
            self.assertEqual(conn.execute("SELECT COUNT(1) FROM pending").fetchone()[0], 0)
        finally:
            conn.close()
        self.assertNotIn(b"unique-line", self.db.read_bytes())

    def test_instance_cannot_claim_another_instances_receipt(self):
        other = self.request("update_note", "append", **self.update["input"])
        other["context"]["instance_ref"] = "inst-other"
        with patch.object(worker, "record", side_effect=PowerLoss):
            with self.assertRaises(PowerLoss):
                self.call(self.update)
        with self.assertRaisesRegex(ValueError, "ACCESS_DENIED"):
            self.call(other)
        self.config["allowed_callers"].append(dict(self.grant, instance_ref="inst-other"))
        with self.assertRaisesRegex(ValueError, "CONFLICT"):
            self.call(other)
        reply = self.call(self.update)
        with self.assertRaisesRegex(ValueError, "CONFLICT"):
            self.call(other)
        self.assertEqual(self.call(self.update), reply)
        self.assertEqual(self.read().count("unique-line"), 1)
        self.assert_clean()

    def test_upgrade_keeps_receipts_from_commits_only_database(self):
        conn = sqlite3.connect(self.db)
        try:
            conn.execute("DROP TABLE pending")
            conn.commit()
        finally:
            conn.close()
        self.assertEqual(self.call(self.create), self.note)
        self.assertEqual(self.read(), "# A\nfirst\n")
        self.assert_clean()

    def test_same_key_retry_after_commit_interruption(self):
        with patch.object(worker, "record", side_effect=PowerLoss):
            with self.assertRaises(PowerLoss):
                self.call(self.update)
        reply = self.call(self.update)
        self.assertEqual(reply, self.call(self.update))
        self.assertEqual(self.read(), "# A\nfirst\nunique-line\n")
        self.assert_clean()
        self.grant["actions"].remove("update_note")
        with self.assertRaisesRegex(ValueError, "ACCESS_DENIED"):
            self.call(self.update)

    def test_create_retry_preserves_first_ref_and_body(self):
        request = self.request("create_note", "second", path="copy.md", markdown="unique-line")
        with patch.object(worker, "record", side_effect=PowerLoss):
            with self.assertRaises(PowerLoss):
                self.call(request)
        path = self.root / "copy.md"
        written = path.read_bytes()
        reply = self.call(request)
        self.assertEqual(reply["revision"], worker.digest(written))
        self.assertEqual(reply["ref"], worker.read(self.root, path)["ref"])
        self.assertEqual(written, path.read_bytes())
        self.assert_clean()

    def test_editor_changed_body_before_missing_receipt_retried(self):
        with patch.object(worker, "record", side_effect=PowerLoss):
            with self.assertRaises(PowerLoss):
                self.call(self.update)
        saved = self.path.read_bytes() + b"editor\n"
        self.path.write_bytes(saved)
        with self.assertRaisesRegex(ValueError, "COMMIT_UNCONFIRMED"):
            self.call(self.update)
        self.assertEqual(self.path.read_bytes(), saved)
        self.assertEqual(self.read().count("unique-line"), 1)
        self.assert_clean()

    def test_recover_after_claim_without_replaying_authorization(self):
        rename = os.rename

        def interrupted(source, dest):
            rename(source, dest)
            raise PowerLoss

        with patch.object(os, "rename", interrupted):
            with self.assertRaises(PowerLoss):
                self.call(self.update)
        self.assertFalse(self.path.exists())
        self.grant["actions"].remove("update_note")
        self.assertEqual(self.read(), "# A\nfirst\n")
        self.grant["actions"].append("update_note")
        self.call(self.update)
        self.assertEqual(self.read(), "# A\nfirst\nunique-line\n")
        self.assert_clean()

    def test_recover_during_restore_then_retry(self):
        rename, link = os.rename, os.link

        def interrupted_claim(source, dest):
            rename(source, dest)
            raise PowerLoss

        def interrupted_restore(source, dest):
            link(source, dest)
            raise PowerLoss

        with patch.object(os, "rename", interrupted_claim), self.assertRaises(PowerLoss):
            self.call(self.update)
        with patch.object(os, "link", interrupted_restore), self.assertRaises(PowerLoss):
            self.read()
        self.assertEqual(self.path.stat().st_nlink, 2)
        self.call(self.update)
        self.assertEqual(self.read().count("unique-line"), 1)
        self.assert_clean()

    def test_recover_after_link_before_cleanup(self):
        link = os.link

        def interrupted(source, dest):
            link(source, dest)
            raise PowerLoss

        with patch.object(os, "link", interrupted):
            with self.assertRaises(PowerLoss):
                self.call(self.update)
        self.assertEqual(self.read(), "# A\nfirst\nunique-line\n")
        self.assertEqual(self.call(self.update)["revision"], worker.digest(self.path.read_bytes()))
        self.assert_clean()

    def test_external_save_between_last_check_and_rename(self):
        rename = os.rename
        initial = self.path.read_bytes()

        def external(source, dest):
            self.path.write_bytes(initial + b"editor\n")
            rename(source, dest)

        with patch.object(os, "rename", external):
            with self.assertRaisesRegex(ValueError, "CONFLICT"):
                self.call(self.update)
        self.assertEqual(self.read(), "# A\nfirst\neditor\n")
        self.path.write_bytes(initial)
        with self.assertRaisesRegex(ValueError, "CONFLICT"):
            self.call(self.update)
        self.assert_clean()

    def test_external_save_between_claim_and_link(self):
        link = os.link
        initial = self.path.read_bytes()

        def external(source, dest):
            if Path(source).name == "next":
                self.path.write_bytes(initial + b"editor\n")
            link(source, dest)

        with patch.object(os, "link", external):
            with self.assertRaisesRegex(ValueError, "CONFLICT"):
                self.call(self.update)
        self.assertEqual(self.read(), "# A\nfirst\neditor\n")
        preserved, = self.root.glob(".loom-write-*/prior")
        self.assertEqual(preserved.read_bytes(), initial)
        self.assertFalse((preserved.parent / "next").exists())

    def test_concurrent_writer_and_retry(self):
        with ThreadPoolExecutor(max_workers=4) as pool:
            replies = list(pool.map(self.call, [self.update] * 4))
        self.assertTrue(all(reply == replies[0] for reply in replies))
        self.assertEqual(self.read(), "# A\nfirst\nunique-line\n")
        mismatch = json.loads(json.dumps(self.update))
        mismatch["input"]["edit"]["markdown"] = "other\n"
        with self.assertRaisesRegex(ValueError, "CONFLICT"):
            self.call(mismatch)
        self.assert_clean()


if __name__ == "__main__":
    unittest.main()
