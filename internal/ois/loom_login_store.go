package ois

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"slices"
	"time"
)

// An issuer shares the existing OIS deployment database. Without Core the
// same SQL runs in a private in-memory SQLite database owned by this Server.
type loomLogin struct {
	config   *LoomLoginConfig
	db       *sql.DB
	scope    string
	postgres bool
	now      func() time.Time
}

func (s *Server) registerLogin() error {
	l := &loomLogin{config: s.cfg.LoomLogin, now: time.Now}
	if s.native != nil {
		store := s.native.store
		l.db, l.postgres = store.DB, store.Postgres()
		l.scope = secretDigest(store.Namespace + "\x00" + l.config.Issuer)
	} else {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			return err
		}
		db.SetMaxOpenConns(1)
		if err := createLoginTables(context.Background(), db); err != nil {
			db.Close()
			return err
		}
		l.db = db
	}
	s.login = l
	s.mux.Handle("/loom-login/{$}", l)
	s.mux.Handle("/loom-login/authorize", l)
	s.mux.Handle("/loom-login/exchange", l)
	s.mux.Handle("/loom-login/logout", l)
	return nil
}

func createLoginTables(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS loom_ois_login_sessions (scope TEXT NOT NULL, sid TEXT NOT NULL, subject TEXT NOT NULL, proof TEXT NOT NULL, expires BIGINT NOT NULL, PRIMARY KEY(scope,sid))",
		"CREATE TABLE IF NOT EXISTS loom_ois_login_codes (scope TEXT NOT NULL, id TEXT NOT NULL, sid TEXT NOT NULL, client TEXT NOT NULL, proof TEXT NOT NULL, redirect TEXT NOT NULL, challenge TEXT NOT NULL, expires BIGINT NOT NULL, PRIMARY KEY(scope,id))",
		"CREATE INDEX IF NOT EXISTS loom_ois_login_by_session ON loom_ois_login_codes(scope,sid)",
		"CREATE INDEX IF NOT EXISTS loom_ois_login_code_expiry ON loom_ois_login_codes(scope,expires)",
		"CREATE INDEX IF NOT EXISTS loom_ois_login_session_expiry ON loom_ois_login_sessions(scope,expires)",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Serialize admission, rotation, redemption and logout for one issuer only.
// PostgreSQL provides a common clock across hosts. SQLite uses a single
// connection and acquires its writer lock on the initial expiry sweep.
func (l *loomLogin) update(ctx context.Context, fn func(context.Context, *sql.Tx, int64) error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := l.now().UnixMilli()
	if l.postgres {
		if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,703243594621))", l.scope); err != nil {
			return err
		}
		if err = tx.QueryRowContext(ctx, "SELECT CAST(EXTRACT(EPOCH FROM clock_timestamp())*1000 AS BIGINT)").Scan(&now); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM loom_ois_login_codes WHERE scope=$1 AND expires<=$2", l.scope, now); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM loom_ois_login_sessions WHERE scope=$1 AND expires<=$2", l.scope, now); err != nil {
		return err
	}
	if err := fn(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

// Bind each record to its original credential without storing that credential
// or a reusable digest of it. Rotation invalidates outstanding grants.
func loginProof(env, id, key string) string {
	mac := hmac.New(sha256.New, []byte(os.Getenv(env)))
	mac.Write([]byte(id + "\x00" + key))
	return hex.EncodeToString(mac.Sum(nil))
}

func (l *loomLogin) revoke(ctx context.Context, tx *sql.Tx, key string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM loom_ois_login_codes WHERE scope=$1 AND sid=$2", l.scope, key); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM loom_ois_login_sessions WHERE scope=$1 AND sid=$2", l.scope, key)
	return err
}

func (l *loomLogin) logout(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	return l.update(ctx, func(ctx context.Context, tx *sql.Tx, _ int64) error { return l.revoke(ctx, tx, key) })
}

func (l *loomLogin) session(ctx context.Context, tx *sql.Tx, key string) (string, int64, error) {
	var subject, proof string
	var expires int64
	err := tx.QueryRowContext(ctx, "SELECT subject, proof, expires FROM loom_ois_login_sessions WHERE scope=$1 AND sid=$2", l.scope, key).Scan(&subject, &proof, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	user, ok := l.config.Users[subject]
	if !ok || !hmac.Equal([]byte(proof), []byte(loginProof(user.TokenEnv, subject, key))) {
		return "", 0, l.revoke(ctx, tx, key)
	}
	return subject, expires, nil
}

func loginInsert(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("login capacity reached")
	}
	return nil
}

func (l *loomLogin) issue(ctx context.Context, key, subject, cookie string, q url.Values) (string, string, error) {
	if key == "" && subject == "" {
		return "", "", nil
	}
	var code string
	err := l.update(ctx, func(ctx context.Context, tx *sql.Tx, now int64) error {
		var expires int64
		if subject != "" {
			if key != "" {
				if err := l.revoke(ctx, tx, key); err != nil {
					return err
				}
			}
			key = secretDigest(cookie)
			expires = now + loginLifetime.Milliseconds()
			proof := loginProof(l.config.Users[subject].TokenEnv, subject, key)
			const insertSession = "INSERT INTO loom_ois_login_sessions (scope,sid,subject,proof,expires) " +
				"SELECT $1,$2,$3,$4,$5 WHERE (SELECT COUNT(*) FROM loom_ois_login_sessions WHERE scope=$1)<$6"
			if err := loginInsert(tx.ExecContext(ctx, insertSession, l.scope, key, subject, proof, expires, loginLimit)); err != nil {
				return err
			}
		} else {
			var err error
			subject, expires, err = l.session(ctx, tx, key)
			if err != nil || subject == "" {
				return err
			}
		}
		if q == nil {
			return nil
		}
		code = loginNonce()
		id, client := secretDigest(code), q.Get("client_id")
		proof := loginProof(l.config.Clients[client].SecretEnv, client, id)
		const insertCode = "INSERT INTO loom_ois_login_codes (scope,id,sid,client,proof,redirect,challenge,expires) " +
			"SELECT $1,$2,$3,$4,$5,$6,$7,$8 WHERE (SELECT COUNT(*) FROM loom_ois_login_codes WHERE scope=$1)<$9"
		return loginInsert(tx.ExecContext(ctx, insertCode, l.scope, id, key, client, proof,
			q.Get("redirect_uri"), q.Get("code_challenge"), min(expires, now+codeLifetime.Milliseconds()), loginLimit))
	})
	return subject, code, err
}

func (l *loomLogin) redeem(ctx context.Context, code, client, redirect, challenge string) (string, error) {
	var subject string
	err := l.update(ctx, func(ctx context.Context, tx *sql.Tx, _ int64) error {
		id := secretDigest(code)
		var key, proof, uri, want string
		err := tx.QueryRowContext(ctx, "DELETE FROM loom_ois_login_codes WHERE scope=$1 AND id=$2 AND client=$3 RETURNING sid, proof, redirect, challenge", l.scope, id, client).Scan(&key, &proof, &uri, &want)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		c := l.config.Clients[client]
		if uri != redirect || !slices.Contains(c.RedirectURIs, uri) ||
			!hmac.Equal([]byte(proof), []byte(loginProof(c.SecretEnv, client, id))) ||
			subtle.ConstantTimeCompare([]byte(challenge), []byte(want)) != 1 {
			return nil
		}
		subject, _, err = l.session(ctx, tx, key)
		return err
	})
	return subject, err
}
