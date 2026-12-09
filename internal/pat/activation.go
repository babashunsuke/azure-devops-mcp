package pat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

var ErrActivationRolledBack = errors.New("activation failed; previous PAT restored and MCP verified; retire the rejected PAT manually")

// ActivationJournal is secret-free, but is stored in a root-only directory.
// Manual retirement is a separate operator attestation, never a remote revoke.
type ActivationJournal struct {
	Version            int        `json:"version"`
	ID                 string     `json:"transaction_id"`
	Kind               string     `json:"kind"`
	Phase              string     `json:"phase"`
	Original           string     `json:"original_generation"`
	Target             string     `json:"target_generation"`
	Fallback           string     `json:"fallback_generation"`
	ConfigID           string     `json:"config_id"`
	Restoring          bool       `json:"restoring"`
	StartedAt          time.Time  `json:"started_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	VerifiedAt         *time.Time `json:"verified_at,omitempty"`
	VerifiedGeneration string     `json:"verified_generation,omitempty"`
	ErrorCode          string     `json:"error_code,omitempty"`
}

func (j ActivationJournal) terminal() bool {
	return j.Phase == "completed" || j.Phase == "rolled_back" || j.Phase == "aborted"
}

func (s Store) ReadActivation() (*ActivationJournal, error) {
	b, err := os.ReadFile(filepath.Join(s.Root, "private", "activation.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot read activation journal")
	}
	if len(b) > 16384 {
		return nil, errors.New("invalid activation journal")
	}
	var j ActivationJournal
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&j) != nil || dec.Decode(new(any)) != io.EOF || j.Version != 1 || !validID(j.ID) || !validID(j.Original) || !validID(j.Target) || !validID(j.Fallback) || len(j.ConfigID) != 64 || j.StartedAt.IsZero() || j.UpdatedAt.IsZero() || j.Target == j.Fallback || (j.Kind != "update" && j.Kind != "rollback") {
		return nil, errors.New("invalid activation journal")
	}
	switch j.Phase {
	case "prepared", "switch_pending", "verifying", "rollback_pending", "rollback_verifying", "manual_intervention", "manual_retirement_required", "completed", "rolled_back", "aborted":
	default:
		return nil, errors.New("invalid activation journal phase")
	}
	switch j.ErrorCode {
	case "", "activation_failed", "candidate_unavailable", "rollback_unavailable", "rollback_failed":
	default:
		return nil, errors.New("invalid activation journal error classification")
	}
	return &j, nil
}

func (s Store) RequireIdle() error {
	j, err := s.ReadActivation()
	if err != nil {
		return err
	}
	if j != nil && !j.terminal() {
		return errors.New("PAT activation is pending; use recover or confirm-retirement before changing credentials")
	}
	return nil
}

func (s Store) privateDir() (string, error) {
	dir := filepath.Join(s.Root, "private")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", errors.New("cannot create private activation directory")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("activation directory must be private")
	}
	return dir, nil
}

func atomicWrite(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".activation-")
	if err != nil {
		return errors.New("cannot stage activation state")
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.New("cannot persist activation state")
	}
	if os.Rename(tmp, path) != nil {
		return errors.New("cannot replace activation state")
	}
	return syncDir(filepath.Dir(path))
}

func (s Store) saveActivation(j *ActivationJournal) error {
	dir, err := s.privateDir()
	if err != nil {
		return err
	}
	j.UpdatedAt = time.Now().UTC()
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return errors.New("cannot encode activation state")
	}
	if err = atomicWrite(filepath.Join(dir, "activation.json"), b); err != nil {
		return err
	}
	return syncDir(s.Root)
}

func (s Store) requireNotRetired(id string) error {
	if !validID(id) {
		return errors.New("invalid retired PAT generation")
	}
	_, err := os.Lstat(filepath.Join(s.Root, "private", "retired-"+id))
	if err == nil {
		return errors.New("PAT generation has been marked retired and cannot be restored")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot inspect PAT retirement state")
	}
	return nil
}

type Activator struct {
	Store      Store
	Config     ActivationConfig
	Controller ActivationController
	Validate   func(context.Context, []byte) error
}

func (a Activator) ready() error {
	if !a.Config.Enabled || a.Controller == nil || a.Validate == nil {
		return errors.New("PAT activation is not configured")
	}
	return a.Config.Validate()
}

// Preflight proves that the service uses the shared probe configuration and
// is not already running a different versioned credential. Legacy PATs have
// no generation ID; a v2 fallback copy is prepared before switching them.
func (a Activator) Preflight(ctx context.Context) error {
	if err := a.ready(); err != nil {
		return err
	}
	if err := a.Store.RequireIdle(); err != nil {
		return err
	}
	id, err := a.Store.current()
	if err != nil {
		return err
	}
	if id == "" {
		return errors.New("register a PAT before activating an update")
	}
	m, err := a.Store.metadata(id)
	if err != nil {
		return err
	}
	response, err := a.Controller.Inspect(ctx, a.Config.ConfigID(""))
	if err != nil {
		return errors.New("activation preflight failed; enable the shared control configuration and restart the MCP service")
	}
	if (m.SchemaVersion == 2 && response.Generation != id) || (m.SchemaVersion != 2 && response.Generation != "") {
		return errors.New("MCP loaded generation differs from stored credentials; reconcile the service before updating")
	}
	return nil
}

// Update and all mutation methods are called under Store.WithLock.
func (a Activator) Update(ctx context.Context, secret []byte, expires time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, a.Config.OperationTimeout)
	defer cancel()
	if err := a.Preflight(ctx); err != nil {
		return err
	}
	now := time.Now().UTC()
	if !expires.After(now) {
		return errors.New("expiration must be in the future")
	}
	original, err := a.Store.current()
	if err != nil {
		return err
	}
	fallback, err := a.Store.versioned(ctx, original)
	if err != nil {
		return err
	}
	target, err := a.Store.Prepare(ctx, secret, Metadata{RegisteredAt: now, ExpiresAt: expires.UTC()}, fallback, a.Validate)
	if err != nil {
		return errors.New("candidate PAT validation or persistence failed; existing credential is unchanged")
	}
	return a.begin(ctx, "update", original, target, fallback)
}

func (a Activator) Rollback(ctx context.Context) error {
	if err := a.ready(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, a.Config.OperationTimeout)
	defer cancel()
	if pending, err := a.Store.ReadActivation(); err != nil {
		return err
	} else if pending != nil && !pending.terminal() {
		if err = a.checkCurrent(pending); err != nil {
			return err
		}
		err = a.restoreAfterFailure(ctx, pending)
		if errors.Is(err, ErrActivationRolledBack) {
			return nil
		}
		return err
	}
	if err := a.Preflight(ctx); err != nil {
		return err
	}
	original, err := a.Store.current()
	if err != nil {
		return err
	}
	m, err := a.Store.metadata(original)
	if err != nil {
		return err
	}
	if err = a.validateGeneration(ctx, m.Previous); err != nil {
		return errors.New("previous PAT cannot be restored")
	}
	target, err := a.Store.versioned(ctx, m.Previous)
	if err != nil {
		return err
	}
	fallback, err := a.Store.versioned(ctx, original)
	if err != nil {
		return err
	}
	return a.begin(ctx, "rollback", original, target, fallback)
}

func (a Activator) begin(ctx context.Context, kind, original, target, fallback string) error {
	newSecret, err := a.Store.token(ctx, target)
	if err != nil {
		return err
	}
	defer clear(newSecret)
	oldSecret, err := a.Store.token(ctx, fallback)
	if err != nil {
		return err
	}
	defer clear(oldSecret)
	if bytes.Equal(newSecret, oldSecret) {
		return errors.New("candidate PAT must differ from the PAT awaiting retirement")
	}
	if previous, err := a.Store.ReadActivation(); err != nil {
		return err
	} else if previous != nil {
		dir, err := a.Store.privateDir()
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(previous, "", "  ")
		if err = atomicWrite(filepath.Join(dir, "history-"+previous.ID+".json"), b); err != nil {
			return err
		}
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	j := &ActivationJournal{Version: 1, ID: id, Kind: kind, Phase: "prepared", Original: original, Target: target, Fallback: fallback, ConfigID: a.Config.ConfigID(""), StartedAt: time.Now().UTC()}
	if err = a.Store.saveActivation(j); err != nil {
		return err
	}
	return a.activate(ctx, j)
}

// RecoverWithReplacement is an explicit manual escape hatch when neither
// saved PAT can restore service. It never requires a healthy running MCP,
// and preserves the failed transaction for investigation.
func (a Activator) RecoverWithReplacement(ctx context.Context, secret []byte, expires time.Time) error {
	if err := a.ready(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, a.Config.OperationTimeout)
	defer cancel()
	j, err := a.Store.ReadActivation()
	if err != nil {
		return err
	}
	if j == nil || j.Phase != "manual_intervention" {
		return errors.New("replacement recovery requires a manual_intervention transaction")
	}
	if err = a.checkCurrent(j); err != nil {
		return err
	}
	now := time.Now().UTC()
	if !expires.After(now) {
		return errors.New("expiration must be in the future")
	}
	original, err := a.Store.current()
	if err != nil {
		return err
	}
	fallback, err := a.Store.versioned(ctx, original)
	if err != nil {
		return err
	}
	target, err := a.Store.Prepare(ctx, secret, Metadata{RegisteredAt: now, ExpiresAt: expires.UTC()}, fallback, a.Validate)
	if err != nil {
		return errors.New("replacement PAT validation or persistence failed; existing credential is unchanged")
	}
	return a.begin(ctx, "update", original, target, fallback)
}

func (a Activator) validateGeneration(ctx context.Context, id string) error {
	if err := a.Store.requireNotRetired(id); err != nil {
		return err
	}
	m, err := a.Store.metadata(id)
	if err != nil {
		return err
	}
	if !m.ExpiresAt.After(time.Now()) {
		return errors.New("PAT generation has expired")
	}
	b, err := a.Store.token(ctx, id)
	if err != nil {
		return err
	}
	defer clear(b)
	if err = a.Validate(ctx, b); err != nil {
		return errors.New("PAT generation remote access verification failed")
	}
	return nil
}

func (a Activator) checkCurrent(j *ActivationJournal) error {
	current, err := a.Store.current()
	if err != nil {
		return err
	}
	if current != j.Original && current != j.Target && current != j.Fallback {
		return errors.New("stored generation changed outside the pending activation; manual reconciliation required")
	}
	if j.ConfigID != a.Config.ConfigID("") {
		return errors.New("activation probe configuration changed; restore the configuration before recovering")
	}
	return nil
}

func (a Activator) activate(ctx context.Context, j *ActivationJournal) error {
	if err := a.checkCurrent(j); err != nil {
		return err
	}
	if err := a.validateGeneration(ctx, j.Target); err != nil {
		current, _ := a.Store.current()
		if current == j.Original {
			j.Phase = "aborted"
			j.ErrorCode = "candidate_unavailable"
			if err = a.Store.saveActivation(j); err != nil {
				return err
			}
			return errors.New("candidate unavailable; existing credentials were not changed")
		}
		return a.restoreAfterFailure(ctx, j)
	}
	j.Phase = "switch_pending"
	j.Restoring = false
	if err := a.Store.saveActivation(j); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return errors.New("activation interrupted before switching; run recover")
	}
	if err := a.Store.activate(j.Target); err != nil {
		return errors.New("PAT switch result requires reconciliation; run recover")
	}
	j.Phase = "verifying"
	if err := a.Store.saveActivation(j); err != nil {
		return errors.New("activation journal update failed after switching; run recover")
	}
	if err := a.restartAndVerify(ctx, j.Target); err != nil {
		return a.restoreAfterFailure(ctx, j)
	}
	now := time.Now().UTC()
	j.VerifiedAt = &now
	j.VerifiedGeneration = j.Target
	j.Phase = "manual_retirement_required"
	j.ErrorCode = ""
	if err := a.Store.saveActivation(j); err != nil {
		return errors.New("service verified but activation state could not be saved; run recover")
	}
	return nil
}

func (a Activator) restartAndVerify(ctx context.Context, generation string) error {
	restartCtx, cancel := context.WithTimeout(ctx, a.Config.RestartTimeout)
	err := a.Controller.Restart(restartCtx)
	cancel()
	if err != nil {
		return errors.New("MCP service restart failed")
	}
	return a.verify(ctx, generation)
}

func (a Activator) verify(ctx context.Context, generation string) error {
	ctx, cancel := context.WithTimeout(ctx, a.Config.VerifyTimeout)
	defer cancel()
	successes := 0
	boot := ""
	for {
		if ctx.Err() != nil {
			return errors.New("MCP live generation verification failed")
		}
		response, err := a.Controller.Verify(ctx, generation, a.Config.ConfigID(""))
		if err == nil && ctx.Err() == nil && response.Generation == generation && validID(response.BootID) {
			if boot != response.BootID {
				boot = response.BootID
				successes = 0
			}
			successes++
			if successes == 3 {
				return nil
			}
		} else {
			successes = 0
			boot = ""
		}
		timer := time.NewTimer(a.Config.VerifyInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.New("MCP live generation verification failed")
		case <-timer.C:
		}
	}
}

func (a Activator) restoreAfterFailure(ctx context.Context, j *ActivationJournal) error {
	// Cancellation of the initiating request must not prevent bounded recovery.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.Config.OperationTimeout)
	defer cancel()
	if err := a.checkCurrent(j); err != nil {
		return err
	}
	if err := a.validateGeneration(cleanup, j.Fallback); err != nil {
		j.Phase = "manual_intervention"
		j.ErrorCode = "rollback_unavailable"
		if err = a.Store.saveActivation(j); err != nil {
			return err
		}
		return errors.New("activation failed and fallback PAT is unavailable; credentials retained; manual recovery required")
	}
	j.Restoring = true
	j.Phase = "rollback_pending"
	j.ErrorCode = "activation_failed"
	if err := a.Store.saveActivation(j); err != nil {
		return err
	}
	if err := a.Store.activate(j.Fallback); err != nil {
		return errors.New("rollback switch requires reconciliation; run recover")
	}
	j.Phase = "rollback_verifying"
	if err := a.Store.saveActivation(j); err != nil {
		return err
	}
	if err := a.restartAndVerify(cleanup, j.Fallback); err != nil {
		j.Phase = "manual_intervention"
		j.ErrorCode = "rollback_failed"
		if err = a.Store.saveActivation(j); err != nil {
			return err
		}
		return errors.New("fallback selected but MCP verification failed; manual recovery required")
	}
	j.Phase = "rolled_back"
	now := time.Now().UTC()
	j.VerifiedAt = &now
	j.VerifiedGeneration = j.Fallback
	if err := a.Store.saveActivation(j); err != nil {
		return err
	}
	return ErrActivationRolledBack
}

func (a Activator) Recover(ctx context.Context) error {
	if err := a.ready(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, a.Config.OperationTimeout)
	defer cancel()
	j, err := a.Store.ReadActivation()
	if err != nil {
		return err
	}
	if j == nil {
		return errors.New("no activation transaction to recover")
	}
	if j.terminal() {
		return nil
	}
	if err = a.checkCurrent(j); err != nil {
		return err
	}
	if j.Restoring {
		return a.restoreAfterFailure(ctx, j)
	}
	if j.Phase == "manual_retirement_required" {
		current, _ := a.Store.current()
		if current == j.Target && a.verify(ctx, j.Target) == nil {
			return nil
		}
	}
	return a.activate(ctx, j)
}

// ConfirmRetirement records the operator's explicit statement that the old
// PAT has been revoked externally. It never calls an Azure DevOps write API.
func (a Activator) ConfirmRetirement(ctx context.Context, id string) error {
	if err := a.ready(); err != nil {
		return err
	}
	j, err := a.Store.ReadActivation()
	if err != nil {
		return err
	}
	if !validID(id) || j == nil || j.ID != id || (j.Phase != "manual_retirement_required" && j.Phase != "completed") {
		return errors.New("transaction is not awaiting manual retirement confirmation")
	}
	if err = a.checkCurrent(j); err != nil {
		return err
	}
	current, _ := a.Store.current()
	if current != j.Target {
		return errors.New("active credentials differ from the verified target")
	}
	if j.Phase == "completed" {
		return nil
	}
	dir, err := a.Store.privateDir()
	if err != nil {
		return err
	}
	// Record retirement before further network activity: the fallback must no
	// longer be restored even if final verification is temporarily unavailable.
	if err = atomicWrite(filepath.Join(dir, "retired-"+j.Fallback), []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
		return err
	}
	if err = a.verify(ctx, j.Target); err != nil {
		return errors.New("retirement recorded but live verification failed; run recover and repeat confirmation")
	}
	j.Phase = "completed"
	now := time.Now().UTC()
	j.VerifiedAt = &now
	j.VerifiedGeneration = j.Target
	return a.Store.saveActivation(j)
}
