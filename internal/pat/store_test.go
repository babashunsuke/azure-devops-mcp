package pat

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This deliberately reversible encoding is used only by tests, never runtime.
type fakeCryptor struct{ fail bool }

func (f fakeCryptor) Encrypt(_ context.Context, b []byte) ([]byte, error) {
	if f.fail {
		return nil, errors.New("encryption unavailable")
	}
	return []byte("test-encrypted:" + string(b)), nil
}
func (f fakeCryptor) Decrypt(_ context.Context, b []byte) ([]byte, error) {
	return []byte(strings.TrimPrefix(string(b), "test-encrypted:")), nil
}

var accept = func(context.Context, []byte) error { return nil }

func TestLifecycleAndFailedUpdate(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	s := Store{Root: t.TempDir(), Cryptor: fakeCryptor{}}
	err := s.WithLock(func() error {
		if err := s.Install(ctx, []byte("old-test-secret"), now.Add(24*time.Hour), now, false, accept); err != nil {
			return err
		}
		original, _ := s.current()
		// Failed validation must never change either PAT or metadata.
		reject := func(context.Context, []byte) error { return errors.New("rejected") }
		if err := s.Install(ctx, []byte("new-test-secret"), now.Add(48*time.Hour), now, true, reject); err == nil {
			t.Fatal("accepted invalid PAT")
		}
		if current, _ := s.current(); current != original {
			t.Fatal("validation failure switched credential")
		}
		s.Cryptor = fakeCryptor{fail: true}
		if err := s.Install(ctx, []byte("new-test-secret"), now.Add(48*time.Hour), now, true, accept); err == nil {
			t.Fatal("accepted encryption failure")
		}
		if current, _ := s.current(); current != original {
			t.Fatal("encryption failure switched credential")
		}
		s.Cryptor = fakeCryptor{}
		if err := s.Install(ctx, []byte("new-test-secret"), now.Add(48*time.Hour), now, true, accept); err != nil {
			return err
		}
		current, _ := s.current()
		if current == original {
			t.Fatal("update did not switch credential")
		}
		meta, err := s.Status(now)
		if err != nil {
			return err
		}
		if !meta.ExpiresAt.Equal(now.Add(48 * time.Hour)) {
			t.Fatal("metadata and credential not switched together")
		}
		b, err := os.ReadFile(filepath.Join(s.Root, "current", "metadata.json"))
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte("secret")) {
			t.Fatal("metadata contains secret")
		}
		for name, want := range map[string]os.FileMode{"pat.cred": 0600, "metadata.json": 0644} {
			info, err := os.Stat(filepath.Join(s.Root, "current", name))
			if err != nil {
				return err
			}
			if info.Mode().Perm() != want {
				t.Fatalf("%s permissions: %o", name, info.Mode().Perm())
			}
		}
		if err := s.Rollback(ctx, now, reject); err == nil {
			t.Fatal("rollback accepted revoked PAT")
		}
		if id, _ := s.current(); id != current {
			t.Fatal("failed rollback changed current")
		}
		if err := s.Rollback(ctx, now.Add(25*time.Hour), accept); err == nil {
			t.Fatal("rollback accepted expired PAT")
		}
		if err := s.Rollback(ctx, now, accept); err != nil {
			return err
		}
		secret, err := s.Token(ctx)
		if err != nil {
			return err
		}
		if string(secret) != "old-test-secret" {
			t.Fatal("rollback did not restore old PAT")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentOperationRefused(t *testing.T) {
	s := Store{Root: t.TempDir()}
	if err := s.WithLock(func() error {
		if err := s.WithLock(func() error { t.Fatal("second operation acquired lock"); return nil }); err == nil {
			t.Fatal("concurrent operation allowed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIncompleteGenerationIgnored(t *testing.T) {
	s := Store{Root: t.TempDir(), Cryptor: fakeCryptor{}}
	ctx := context.Background()
	now := time.Now()
	if err := s.WithLock(func() error {
		if err := s.Install(ctx, []byte("old-test-secret"), now.Add(time.Hour), now, false, accept); err != nil {
			return err
		}
		if err := os.Mkdir(filepath.Join(s.Root, strings.Repeat("a", 32)), 0755); err != nil {
			return err
		}
		secret, err := s.Token(ctx)
		if err != nil {
			return err
		}
		if string(secret) != "old-test-secret" {
			t.Fatal("incomplete generation used")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialBoundAndRedaction(t *testing.T) {
	p := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(p, []byte(strings.Repeat("SENSITIVE", 200)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCredential(p); err == nil || strings.Contains(err.Error(), "SENSITIVE") {
		t.Fatal("oversized credential accepted or leaked")
	}
	if _, err := ReadStatus(p, time.Now()); err == nil || strings.Contains(err.Error(), "SENSITIVE") {
		t.Fatal("invalid metadata accepted or leaked")
	}
}

func TestCheckCrossedThresholdAndRetry(t *testing.T) {
	s := Store{Root: t.TempDir(), Cryptor: fakeCryptor{}}
	ctx := context.Background()
	now := time.Now()
	if err := s.WithLock(func() error {
		if err := s.Install(ctx, []byte("test-secret"), now.Add(2*24*time.Hour), now, false, accept); err != nil {
			return err
		}
		status, err := s.Status(now)
		if err != nil {
			return err
		}
		c := Config{StoreDir: s.Root}
		c.Notification.Method = "invalid"
		if Check(ctx, c, status) == nil {
			t.Fatal("invalid notification accepted")
		}
		marker := filepath.Join(s.Root, "current", "notified-3")
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatal("failed notification recorded as delivered")
		}
		c.Notification.Method = "stdout"
		if err := Check(ctx, c, status); err != nil {
			return err
		}
		info, err := os.Stat(marker)
		if err != nil {
			return err
		}
		if err := Check(ctx, c, status); err != nil {
			return err
		}
		again, err := os.Stat(marker)
		if err != nil {
			return err
		}
		if !info.ModTime().Equal(again.ModTime()) {
			t.Fatal("duplicate notification rewritten")
		}
		status.ExpiresAt = now.Add(-time.Second)
		if err := Check(ctx, c, status); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(s.Root, "current", "notified-0")); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
