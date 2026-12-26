import unittest
from unittest.mock import patch

from ci.registry_scope import choose, select


class RegistryScopeTest(unittest.TestCase):
    def test_managed_only(self):
        self.assertEqual(select([
            "apps/filesystem/app.yaml", "apps/filesystem/contract/actions.json",
            "docs/spec/README.md", "internal/oic/distribution_test.go", "cmd/ois/commands.go",
            "ci/build.py", ".github/workflows/registry.yml",
        ]), ["filesystem"])

    def test_full_matrix(self):
        for other in ["go.mod", "shared/codec.go", "internal/protocol/schema.go", "internal/packagesearch/query.go",
                      "scripts/workspace/bundle.yaml", "apps/shell/app.yaml", "unknown"]:
            with self.subTest(other=other):
                self.assertEqual(select(["apps/filesystem/app.yaml", other]), [])
        self.assertEqual(select([".github/workflows/registry.yml"]), ["filesystem"])
        self.assertEqual(select(["ci/registry_pack.py", "ci/send.py"]), ["filesystem"])
        self.assertEqual(select(["ci/send.py", "apps/browser/app.yaml"]), [])
        self.assertEqual(choose("workflow_dispatch", "a" * 40, "b" * 40), [])
        self.assertEqual(choose("push", "", "b" * 40), [])

    @patch("ci.registry_scope.subprocess.run")
    def test_push_and_missing_base(self, run):
        run.return_value.returncode = 0
        run.return_value.stdout = b"apps/filesystem/app.yaml\0"
        self.assertEqual(choose("push", "a" * 40, "b" * 40), ["filesystem"])
        self.assertIn("--no-renames", run.call_args.args[0])
        run.return_value.returncode = 128
        self.assertEqual(choose("push", "a" * 40, "b" * 40), [])
