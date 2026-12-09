package pat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testController struct {
	store        Store
	loaded       string
	boot         int
	restarts     int
	failToken    map[string]bool
	failRestarts int
	cancel       context.CancelFunc
}

func (c *testController) Restart(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.restarts++
	if c.failRestarts > 0 {
		c.failRestarts--
		return errors.New("SENSITIVE restart failure")
	}
	id, err := c.store.current()
	if err != nil {
		return err
	}
	c.loaded = id
	c.boot++
	return nil
}
func (c *testController) Inspect(context.Context, string) (ControlResponse, error) {
	return ControlResponse{Generation: c.loaded, BootID: fmt.Sprintf("%032x", c.boot+1), Result: "ok"}, nil
}
func (c *testController) Verify(ctx context.Context, id, _ string) (ControlResponse, error) {
	if err := ctx.Err(); err != nil {
		return ControlResponse{}, err
	}
	if c.cancel != nil && c.restarts == 1 {
		cancel := c.cancel
		c.cancel = nil
		cancel()
		return ControlResponse{}, context.Canceled
	}
	secret, err := c.store.token(ctx, id)
	if err != nil {
		return ControlResponse{}, err
	}
	defer clear(secret)
	if c.loaded != id || c.failToken[string(secret)] {
		return ControlResponse{}, errors.New("SENSITIVE verification failure")
	}
	return c.Inspect(ctx, "")
}

func activationFixture(t *testing.T) (Store, Activator, *testController) {
	t.Helper()
	s := Store{Root: t.TempDir(), Cryptor: fakeCryptor{}}
	if err := s.WithLock(func() error {
		return s.Install(context.Background(), []byte("old-test-secret"), time.Now().Add(48*time.Hour), time.Now(), false, accept)
	}); err != nil {
		t.Fatal(err)
	}
	id, _ := s.current()
	ctrl := &testController{store: s, loaded: id, failToken: map[string]bool{}}
	cfg := ActivationConfig{Enabled: true, Organization: "org", Probes: []Probe{{Project: "Proj", WorkItemID: 1}}, RestartTimeout: time.Second, VerifyTimeout: 30 * time.Millisecond, VerifyInterval: 2 * time.Millisecond, OperationTimeout: 5 * time.Second}
	a := Activator{Store: s, Config: cfg, Controller: ctrl, Validate: accept}
	return s, a, ctrl
}

func locked(t *testing.T, s Store, fn func() error) {
	t.Helper()
	if err := s.WithLock(fn); err != nil {
		t.Fatal(err)
	}
}

func TestActivatedUpdateAndManualRetirement(t *testing.T) {
	s, a, ctrl := activationFixture(t)
	locked(t, s, func() error {
		old, _ := s.current()
		if err := a.Update(context.Background(), []byte("new-test-secret"), time.Now().Add(72*time.Hour)); err != nil {
			return err
		}
		j, err := s.ReadActivation()
		if err != nil {
			return err
		}
		if j.Phase != "manual_retirement_required" || j.Fallback != old || ctrl.restarts != 1 || j.VerifiedAt == nil {
			t.Fatalf("unexpected transaction: %+v", j)
		}
		if err := s.Install(context.Background(), []byte("another-test-secret"), time.Now().Add(time.Hour), time.Now(), true, accept); err == nil {
			t.Fatal("manual update bypassed pending transaction")
		}
		if err := s.Rollback(context.Background(), time.Now(), accept); err == nil {
			t.Fatal("manual rollback bypassed pending transaction")
		}
		if err := a.ConfirmRetirement(context.Background(), strings.Repeat("f", 32)); err == nil {
			t.Fatal("wrong transaction acknowledged")
		}
		if err := a.ConfirmRetirement(context.Background(), j.ID); err != nil {
			return err
		}
		j, err = s.ReadActivation()
		if err != nil {
			return err
		}
		if j.Phase != "completed" {
			t.Fatal(j.Phase)
		}
		if err = s.Rollback(context.Background(), time.Now(), accept); err == nil {
			t.Fatal("retired generation was restorable")
		}
		return nil
	})
}

func TestActivationFailureRestoresLiveService(t *testing.T) {
	for _, mode := range []string{"remote", "restart", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			s, a, ctrl := activationFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch mode {
			case "remote":
				ctrl.failToken["new-test-secret"] = true
			case "restart":
				ctrl.failRestarts = 1
			case "cancelled":
				ctrl.cancel = cancel
			}
			locked(t, s, func() error {
				old, _ := s.current()
				err := a.Update(ctx, []byte("new-test-secret"), time.Now().Add(72*time.Hour))
				if !errors.Is(err, ErrActivationRolledBack) {
					t.Fatalf("expected verified restoration: %v", err)
				}
				current, _ := s.current()
				j, e := s.ReadActivation()
				if e != nil {
					return e
				}
				if current != old || ctrl.loaded != old || j.Phase != "rolled_back" || ctrl.restarts != 2 {
					t.Fatalf("failed restoration: current=%s loaded=%s journal=%+v", current, ctrl.loaded, j)
				}
				if strings.Contains(err.Error(), "SENSITIVE") {
					t.Fatal("child error leaked")
				}
				return nil
			})
		})
	}
}

func TestLegacyCredentialHasVersionedFallback(t *testing.T) {
	s, a, ctrl := activationFixture(t)
	locked(t, s, func() error {
		original, _ := s.current()
		now := time.Now()
		// Simulate the exact original on-disk format, including missing identity.
		encrypted, _ := s.Cryptor.Encrypt(context.Background(), []byte("old-test-secret"))
		if err := os.WriteFile(filepath.Join(s.Root, original, "pat.cred"), encrypted, 0600); err != nil {
			return err
		}
		b, _ := json.Marshal(generation{Metadata: Metadata{RegisteredAt: now, ExpiresAt: now.Add(48 * time.Hour)}})
		if err := os.WriteFile(filepath.Join(s.Root, original, "metadata.json"), b, 0644); err != nil {
			return err
		}
		ctrl.loaded = ""
		ctrl.failToken["new-test-secret"] = true
		err := a.Update(context.Background(), []byte("new-test-secret"), now.Add(72*time.Hour))
		if !errors.Is(err, ErrActivationRolledBack) {
			t.Fatal(err)
		}
		j, e := s.ReadActivation()
		if e != nil {
			return e
		}
		if j.Fallback == original || ctrl.loaded != j.Fallback {
			t.Fatal("legacy PAT was restored without a bound generation")
		}
		token, e := s.Token(context.Background())
		if e != nil {
			return e
		}
		if string(token) != "old-test-secret" {
			t.Fatal("restored the wrong token")
		}
		return nil
	})
}

func TestUnavailableFallbackRequiresIntervention(t *testing.T) {
	for _, mode := range []string{"expired", "revoked", "service_failed"} {
		t.Run(mode, func(t *testing.T) {
			s, a, ctrl := activationFixture(t)
			ctrl.failToken["new-test-secret"] = true
			locked(t, s, func() error {
				old, _ := s.current()
				if mode == "expired" {
					m, err := s.metadata(old)
					if err != nil {
						return err
					}
					m.ExpiresAt = time.Now().Add(-time.Hour)
					b, _ := json.Marshal(m)
					if err = os.WriteFile(filepath.Join(s.Root, old, "metadata.json"), b, 0644); err != nil {
						return err
					}
				} else if mode == "revoked" {
					a.Validate = func(_ context.Context, b []byte) error {
						if string(b) == "old-test-secret" {
							return errors.New("SENSITIVE revoked")
						}
						return nil
					}
				} else {
					ctrl.failToken["old-test-secret"] = true
				}
				err := a.Update(context.Background(), []byte("new-test-secret"), time.Now().Add(72*time.Hour))
				if err == nil || strings.Contains(err.Error(), "SENSITIVE") {
					t.Fatalf("failure ignored or leaked: %v", err)
				}
				j, e := s.ReadActivation()
				if e != nil {
					return e
				}
				if j.Phase != "manual_intervention" {
					t.Fatal(j.Phase)
				}
				current, _ := s.current()
				if mode != "service_failed" && current != j.Target {
					t.Fatal("unusable fallback was selected")
				}
				return nil
			})
		})
	}
}

func TestRecoverInterruptedTransitions(t *testing.T) {
	for _, phase := range []string{"prepared", "switch_pending_before", "switch_pending_after", "verifying", "rollback_pending", "rollback_verifying"} {
		t.Run(phase, func(t *testing.T) {
			s, a, ctrl := activationFixture(t)
			locked(t, s, func() error {
				old, _ := s.current()
				now := time.Now()
				target, err := s.Prepare(context.Background(), []byte("new-test-secret"), Metadata{RegisteredAt: now, ExpiresAt: now.Add(72 * time.Hour)}, old, accept)
				if err != nil {
					return err
				}
				id, _ := randomID()
				j := &ActivationJournal{Version: 1, ID: id, Kind: "update", Phase: phase, Original: old, Target: target, Fallback: old, ConfigID: a.Config.ConfigID(""), StartedAt: now}
				if strings.HasPrefix(phase, "switch_pending") {
					j.Phase = "switch_pending"
				}
				if phase == "switch_pending_after" || phase == "verifying" || phase == "rollback_pending" {
					if err = s.activate(target); err != nil {
						return err
					}
					ctrl.loaded = target
				}
				if strings.HasPrefix(phase, "rollback_") {
					j.Restoring = true
				}
				if err = s.saveActivation(j); err != nil {
					return err
				}
				err = a.Recover(context.Background())
				if j.Restoring {
					if !errors.Is(err, ErrActivationRolledBack) {
						t.Fatal(err)
					}
				} else if err != nil {
					return err
				}
				actual, e := s.ReadActivation()
				if e != nil {
					return e
				}
				current, _ := s.current()
				if j.Restoring {
					if actual.Phase != "rolled_back" || current != old || ctrl.loaded != old {
						t.Fatal("rollback not recovered")
					}
				} else if actual.Phase != "manual_retirement_required" || current != target || ctrl.loaded != target {
					t.Fatal("activation not recovered")
				}
				return nil
			})
		})
	}
}

func TestPendingActivationCanBeExplicitlyRolledBack(t *testing.T) {
	s, a, ctrl := activationFixture(t)
	locked(t, s, func() error {
		old, _ := s.current()
		if err := a.Update(context.Background(), []byte("new-test-secret"), time.Now().Add(72*time.Hour)); err != nil {
			return err
		}
		if err := a.Rollback(context.Background()); err != nil {
			return err
		}
		current, _ := s.current()
		if current != old || ctrl.loaded != old {
			t.Fatal("explicit rollback not applied")
		}
		return nil
	})
}

func TestJournalCorruptionBlocksMutationWithoutLeaking(t *testing.T) {
	s, _, _ := activationFixture(t)
	locked(t, s, func() error {
		dir, err := s.privateDir()
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(dir, "activation.json"), []byte(`{"pat":"SENSITIVE"}`), 0600); err != nil {
			return err
		}
		err = s.RequireIdle()
		if err == nil || strings.Contains(err.Error(), "SENSITIVE") {
			t.Fatal("journal corruption ignored or leaked")
		}
		return nil
	})
}

func TestManualReplacementRecoversWhenBothSavedPATsFail(t *testing.T) {
	s, a, ctrl := activationFixture(t)
	ctrl.failToken["new-test-secret"] = true
	a.Validate = func(_ context.Context, b []byte) error {
		if string(b) == "old-test-secret" {
			return errors.New("old PAT revoked")
		}
		return nil
	}
	locked(t, s, func() error {
		if err := a.Update(context.Background(), []byte("new-test-secret"), time.Now().Add(72*time.Hour)); err == nil {
			t.Fatal("expected intervention")
		}
		failed, err := s.ReadActivation()
		if err != nil {
			return err
		}
		if failed.Phase != "manual_intervention" {
			t.Fatal(failed.Phase)
		}
		if err = a.RecoverWithReplacement(context.Background(), []byte("replacement-test-secret"), time.Now().Add(72*time.Hour)); err != nil {
			return err
		}
		active, err := s.ReadActivation()
		if err != nil {
			return err
		}
		if active.ID == failed.ID || active.Phase != "manual_retirement_required" || active.Target != ctrl.loaded {
			t.Fatal("replacement not activated")
		}
		if _, err = os.Stat(filepath.Join(s.Root, "private", "history-"+failed.ID+".json")); err != nil {
			return err
		}
		return nil
	})
}

func TestSamePATCannotBeActivatedUnderAnotherGeneration(t *testing.T) {
	s, a, ctrl := activationFixture(t)
	locked(t, s, func() error {
		before, _ := s.current()
		if err := a.Update(context.Background(), []byte("old-test-secret"), time.Now().Add(72*time.Hour)); err == nil {
			t.Fatal("same token could be retired as its own replacement")
		}
		after, _ := s.current()
		if after != before || ctrl.restarts != 0 {
			t.Fatal("same token changed the running generation")
		}
		return nil
	})
}

func TestRejectedCandidateNeverRestartsOrSwitches(t *testing.T) {
	for _, mode := range []string{"validation", "encryption", "loaded_mismatch"} {
		t.Run(mode, func(t *testing.T) {
			s, a, ctrl := activationFixture(t)
			switch mode {
			case "validation":
				a.Validate = func(context.Context, []byte) error { return errors.New("SENSITIVE validation error") }
			case "encryption":
				s.Cryptor = fakeCryptor{fail: true}
				a.Store = s
			case "loaded_mismatch":
				ctrl.loaded = strings.Repeat("f", 32)
			}
			locked(t, s, func() error {
				before, _ := s.current()
				err := a.Update(context.Background(), []byte("new-test-secret"), time.Now().Add(72*time.Hour))
				if err == nil || strings.Contains(err.Error(), "SENSITIVE") {
					t.Fatal("candidate failure ignored or leaked")
				}
				after, _ := s.current()
				if before != after || ctrl.restarts != 0 {
					t.Fatal("rejected candidate changed running credentials")
				}
				return nil
			})
		})
	}
}
