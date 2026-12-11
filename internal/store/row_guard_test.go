package store

// b.rho: package-local tests exercise the connection helper on an existing
// transaction. Public locked-check coverage is in row_version_test.go.

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
)

func TestRowGuardConnectionUsesCallerTransaction(t *testing.T) {
	for _, mode := range []string{"match uncommitted revision", "stale", "absent"} {
		t.Run(mode, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			insertRelay(t, s, relayReq(tokenA))
			before, err := s.GetSpawn(relayID)
			if err != nil {
				t.Fatal(err)
			}
			requests := requestDump(t, path)
			other, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			other.SetMaxOpenConns(1)
			if _, err := other.Exec("PRAGMA busy_timeout = 0"); err != nil {
				t.Fatal(err)
			}
			rollback := errors.New("test: roll back the caller's transaction")
			var comparison error
			var lockKept bool
			err = s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
				// Deliberately uncommitted: a helper using another connection
				// sees the wrong revision (or deadlocks on this write lock).
				if _, err := conn.ExecContext(ctx, `UPDATE spawns SET row_version = row_version + 1 WHERE instance_id = ?`, relayID); err != nil {
					return err
				}
				target, expected := relayID, before.RowVersion+1
				if mode == "stale" {
					expected--
				} else if mode == "absent" {
					target = "absent-row-guard"
				}
				comparison = checkRowVersion(ctx, conn, target, expected)
				// The helper must neither commit nor roll back its caller.
				_, lockErr := other.Exec("BEGIN IMMEDIATE")
				lockKept = isBusy(lockErr)
				if lockErr == nil {
					_, _ = other.Exec("ROLLBACK")
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatalf("caller transaction must return its rollback reason; got %T", err)
			}
			if !lockKept {
				t.Error("connection comparison released its caller's write lock")
			}
			switch mode {
			case "match uncommitted revision":
				if comparison != nil {
					t.Errorf("comparison must see the supplied connection's uncommitted version; got %T", comparison)
				}
			case "stale":
				var mismatch *RowVersionMismatch
				if !errors.As(comparison, &mismatch) || mismatch == nil {
					t.Errorf("connection comparison must return *RowVersionMismatch; got %T", comparison)
				} else if mismatch.RowVersion != before.RowVersion+1 || mismatch.State != before.State {
					t.Error("connection mismatch lost the uncommitted current version or raw state")
				}
			case "absent":
				if !errors.Is(comparison, ErrSpawnNotFound) {
					t.Errorf("absent connection comparison must wrap ErrSpawnNotFound; got %T", comparison)
				}
			}
			if after, err := s.GetSpawn(relayID); err != nil || !reflect.DeepEqual(after, before) {
				t.Error("connection comparison escaped the caller's rollback")
			}
			if !reflect.DeepEqual(requestDump(t, path), requests) {
				t.Error("connection comparison changed permission requests")
			}
		})
	}
}

func TestRowGuardConnectionPropagatesReadFailure(t *testing.T) {
	for _, mode := range []string{"cancelled context", "closed connection"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := newRelayRow(t, "off", StateWaiting)
			sp, err := s.GetSpawn(relayID)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			conn, err := s.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			want := context.Canceled
			if mode == "cancelled context" {
				cancel()
			} else {
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
				want = sql.ErrConnDone
			}
			if err := checkRowVersion(ctx, conn, relayID, sp.RowVersion); !errors.Is(err, want) {
				t.Errorf("connection comparison must preserve %v; got %T", want, err)
			}
		})
	}
}
