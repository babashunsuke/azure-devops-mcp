package pat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const CredentialName = "azure-devops-pat"

// Cryptor is separated so lifecycle tests need neither root nor a TPM.
type Cryptor interface {
	Encrypt(context.Context, []byte) ([]byte, error)
	Decrypt(context.Context, []byte) ([]byte, error)
}

type SystemdCryptor struct{}

func (SystemdCryptor) Encrypt(ctx context.Context, secret []byte) ([]byte, error) {
	return crypt(ctx, secret, "encrypt", "--name="+CredentialName, "--with-key=host+tpm2", "-", "-")
}
func (SystemdCryptor) Decrypt(ctx context.Context, encrypted []byte) ([]byte, error) {
	return crypt(ctx, encrypted, "decrypt", "--name="+CredentialName, "-", "-")
}
func crypt(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/systemd-creds", args...)
	cmd.Stdin = bytes.NewReader(input)
	// Never forward child stderr: diagnostics may include sensitive input.
	out, err := cmd.Output()
	if err != nil {
		clear(out)
		return nil, errors.New("systemd credential operation failed; verify host key and TPM2 availability")
	}
	return out, nil
}

type generation struct {
	Metadata
	Previous string `json:"previous,omitempty"`
}

// Store uses a single atomic symlink switch for encrypted PAT and metadata.
// Root must be a root-owned local filesystem directory in production.
type Store struct {
	Root    string
	Cryptor Cryptor
}

func (s Store) WithLock(fn func() error) error {
	if err := os.MkdirAll(s.Root, 0755); err != nil {
		return errors.New("cannot create PAT store")
	}
	info, err := os.Lstat(s.Root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("PAT store must be a directory without group or world write permission")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("PAT store must be owned by the invoking user (root in production)")
	}
	f, err := os.OpenFile(filepath.Join(s.Root, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errors.New("cannot open PAT lock")
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another PAT operation is running")
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
func (s Store) current() (string, error) {
	id, err := os.Readlink(filepath.Join(s.Root, "current"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !validID(id) {
		return "", errors.New("invalid PAT generation pointer")
	}
	return id, nil
}
func (s Store) metadata(id string) (generation, error) {
	var g generation
	if !validID(id) {
		return g, errors.New("PAT is not registered")
	}
	b, err := os.ReadFile(filepath.Join(s.Root, id, "metadata.json"))
	if err != nil || json.Unmarshal(b, &g) != nil || g.RegisteredAt.IsZero() || g.ExpiresAt.IsZero() || (g.Previous != "" && !validID(g.Previous)) {
		return g, errors.New("invalid PAT generation metadata")
	}
	if (g.SchemaVersion != 0 && g.SchemaVersion != 2) || (g.SchemaVersion == 2 && g.Generation != id) || (g.SchemaVersion == 0 && g.Generation != "") {
		return g, errors.New("invalid PAT generation identity")
	}
	return g, nil
}
func (s Store) Status(now time.Time) (Status, error) {
	return ReadStatus(filepath.Join(s.Root, "current", "metadata.json"), now)
}
func (s Store) Token(ctx context.Context) ([]byte, error) {
	id, err := s.current()
	if err != nil {
		return nil, err
	}
	return s.token(ctx, id)
}
func (s Store) token(ctx context.Context, id string) ([]byte, error) {
	if !validID(id) {
		return nil, errors.New("PAT is not registered")
	}
	b, err := os.ReadFile(filepath.Join(s.Root, id, "pat.cred"))
	if err != nil {
		return nil, errors.New("cannot read encrypted PAT")
	}
	plain, err := s.Cryptor.Decrypt(ctx, b)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	c, err := decodeCredential(plain)
	if err != nil {
		return nil, err
	}
	if c.Generation != "" && c.Generation != id {
		return nil, errors.New("PAT credential generation mismatch")
	}
	return []byte(c.Token), nil
}

// Install must be called inside WithLock. It preserves the old generation;
// validation must succeed before any credential pointer is changed.
func (s Store) Install(ctx context.Context, secret []byte, expires, now time.Time, update bool, validate func(context.Context, []byte) error) error {
	if err := s.RequireIdle(); err != nil {
		return err
	}
	old, err := s.current()
	if err != nil {
		return err
	}
	if update && old == "" {
		return errors.New("PAT is not registered; use register")
	}
	if !update && old != "" {
		return errors.New("PAT is already registered; use update")
	}
	if !expires.After(now) {
		return errors.New("expiration must be in the future")
	}
	id, err := s.Prepare(ctx, secret, Metadata{RegisteredAt: now.UTC(), ExpiresAt: expires.UTC()}, old, validate)
	if err != nil {
		return err
	}
	return s.activate(id)
}

// Prepare persists an immutable version 2 generation without activating it.
// The caller holds WithLock and checks expiration appropriate to its operation.
func (s Store) Prepare(ctx context.Context, secret []byte, metadata Metadata, previous string, validate func(context.Context, []byte) error) (string, error) {
	if previous != "" && !validID(previous) {
		return "", errors.New("invalid previous PAT generation")
	}
	if err := validate(ctx, secret); err != nil {
		return "", err
	}
	id, err := randomID()
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(credentialEnvelope{Version: 2, Generation: id, PAT: string(secret)})
	if err != nil {
		return "", errors.New("cannot encode PAT credential")
	}
	defer clear(payload)
	encrypted, err := s.Cryptor.Encrypt(ctx, payload)
	if err != nil {
		return "", err
	}
	// Verify that this host can decrypt the new credential before switching.
	plain, err := s.Cryptor.Decrypt(ctx, encrypted)
	if err != nil {
		return "", err
	}
	match := bytes.Equal(plain, payload)
	clear(plain)
	if !match {
		return "", errors.New("credential round-trip verification failed")
	}
	dir := filepath.Join(s.Root, id)
	if err = os.Mkdir(dir, 0755); err != nil {
		return "", errors.New("cannot create PAT generation")
	}
	if err = os.Chmod(dir, 0755); err != nil {
		return "", errors.New("cannot set PAT directory permissions")
	}
	// Incomplete generations are intentionally harmless: current is unchanged.
	if err = writeSync(filepath.Join(dir, "pat.cred"), encrypted, 0600); err != nil {
		return "", err
	}
	metadata.SchemaVersion = 2
	metadata.Generation = id
	b, _ := json.MarshalIndent(generation{Metadata: metadata, Previous: previous}, "", "  ")
	if err = writeSync(filepath.Join(dir, "metadata.json"), b, 0644); err != nil {
		return "", err
	}
	if err = syncDir(dir); err != nil {
		return "", err
	}
	if err = syncDir(s.Root); err != nil {
		return "", err
	}
	return id, nil
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.New("cannot allocate PAT operation identifier")
	}
	return hex.EncodeToString(b[:]), nil
}

// versioned creates a recoverable copy of a legacy credential, without
// modifying the original generation or changing current.
func (s Store) versioned(ctx context.Context, id string) (string, error) {
	m, err := s.metadata(id)
	if err != nil {
		return "", err
	}
	if m.SchemaVersion == 2 && m.Generation == id {
		return id, nil
	}
	secret, err := s.token(ctx, id)
	if err != nil {
		return "", err
	}
	defer clear(secret)
	return s.Prepare(ctx, secret, m.Metadata, m.Previous, func(context.Context, []byte) error { return nil })
}

// Rollback validates the previous PAT again, since local expiration cannot
// detect revocation in Azure DevOps. It never revokes either token.
func (s Store) Rollback(ctx context.Context, now time.Time, validate func(context.Context, []byte) error) error {
	if err := s.RequireIdle(); err != nil {
		return err
	}
	id, err := s.current()
	if err != nil {
		return err
	}
	g, err := s.metadata(id)
	if err != nil {
		return err
	}
	prev, err := s.metadata(g.Previous)
	if err != nil {
		return errors.New("no previous PAT generation available")
	}
	if err = s.requireNotRetired(g.Previous); err != nil {
		return err
	}
	if !prev.ExpiresAt.After(now) {
		return errors.New("previous PAT has expired")
	}
	secret, err := s.token(ctx, g.Previous)
	if err != nil {
		return err
	}
	defer clear(secret)
	if err = validate(ctx, secret); err != nil {
		return err
	}
	return s.activate(g.Previous)
}
func (s Store) activate(id string) error {
	if !validID(id) {
		return errors.New("invalid PAT generation")
	}
	tmp, err := os.MkdirTemp(s.Root, ".switch-")
	if err != nil {
		return errors.New("cannot stage PAT pointer")
	}
	defer os.Remove(tmp)
	link := filepath.Join(tmp, "current")
	if err = os.Symlink(id, link); err != nil {
		return errors.New("cannot stage PAT pointer")
	}
	// The relative target is interpreted only after rename into Root.
	if err = os.Rename(link, filepath.Join(s.Root, "current")); err != nil {
		os.Remove(link)
		return errors.New("cannot switch PAT generation")
	}
	return syncDir(s.Root)
}
func writeSync(path string, b []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return errors.New("cannot create PAT generation file")
	}
	if err = f.Chmod(mode); err != nil {
		f.Close()
		return errors.New("cannot set PAT file permissions")
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.New("cannot persist PAT generation file")
	}
	return nil
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return errors.New("cannot open PAT directory")
	}
	defer f.Close()
	if f.Sync() != nil {
		return errors.New("cannot sync PAT directory; inspect current generation before retrying")
	}
	return nil
}

// Prompt accepts a secret via systemd's non-echoing terminal prompt. The PAT
// is never an argv or environment value and no plaintext file is created.
func Prompt(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/systemd-ask-password", "--timeout=120s", "Azure DevOps PAT:")
	// Allow the prompt to restore terminal settings when cancelled.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		clear(b)
		return nil, errors.New("PAT input cancelled or unavailable")
	}
	secret := bytes.TrimSpace(b)
	if len(secret) < 8 || len(secret) > 1024 || strings.ContainsAny(string(secret), " \t\r\n\x00") {
		clear(b)
		return nil, errors.New("invalid PAT input")
	}
	return secret, nil
}
