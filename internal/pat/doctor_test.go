package pat

import (
	"strings"
	"testing"
	"time"
)

func statusAt(expires time.Time, now time.Time) Status {
	return Status{
		Managed:          true,
		Metadata:         Metadata{Generation: "g1", RegisteredAt: now.Add(-30 * 24 * time.Hour), ExpiresAt: expires},
		State:            "valid",
		ExpirationSource: "operator",
	}
}

// TestDiagnoseStates pins the wording for each PAT condition. The message is
// what an operator sees in "systemctl status", so the important part is that
// every finding names the command to run.
func TestDiagnoseStates(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		status   Status
		severity Severity
		want     []string // substrings expected in Summary or Action
	}{
		{
			name:     "unmanaged",
			status:   Status{},
			severity: SeverityError,
			want:     []string{"PAT が未設定", "azdo-pat register"},
		},
		{
			name:     "healthy",
			status:   statusAt(now.Add(90*24*time.Hour), now),
			severity: SeverityOK,
			want:     []string{"正常", "残り 90 日"},
		},
		{
			name:     "warning 14 days",
			status:   statusAt(now.Add(10*24*time.Hour), now),
			severity: SeverityWarning,
			want:     []string{"期限が近づいています", "azdo-pat update --activate"},
		},
		{
			name:     "error 3 days",
			status:   statusAt(now.Add(1*24*time.Hour), now),
			severity: SeverityError,
			want:     []string{"期限が迫っています", "azdo-pat update --activate"},
		},
		{
			name:     "expired",
			status:   statusAt(now.Add(-2*24*time.Hour), now),
			severity: SeverityError,
			want:     []string{"有効期限が切れています", "azdo-pat update --activate"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ds := Diagnose(c.status, now)
			if got := Worst(ds); got != c.severity {
				t.Fatalf("severity = %v, want %v (findings: %+v)", got, c.severity, ds)
			}
			combined := ""
			for _, d := range ds {
				combined += d.Summary + " " + d.Action + "\n"
			}
			for _, w := range c.want {
				if !strings.Contains(combined, w) {
					t.Errorf("missing %q in:\n%s", w, combined)
				}
			}
		})
	}
}

// TestDiagnoseGenerationMismatch checks that a service still running an older
// PAT is reported with the restart command.
func TestDiagnoseGenerationMismatch(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	st := statusAt(now.Add(90*24*time.Hour), now)
	st.Generation = "new"
	st.LoadedGeneration = "old"
	matches := false
	st.GenerationMatches = &matches

	ds := Diagnose(st, now)
	if Worst(ds) != SeverityError {
		t.Fatalf("severity = %v", Worst(ds))
	}
	joined := ""
	for _, d := range ds {
		joined += d.Summary + d.Action
	}
	if !strings.Contains(joined, "古い PAT") || !strings.Contains(joined, "systemctl restart azure-devops-mcp") {
		t.Fatalf("mismatch not actionable: %s", joined)
	}
}

// TestDiagnoseIncompleteActivation checks that a non-terminal journal is
// reported as needing recover or rollback.
func TestDiagnoseIncompleteActivation(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	st := statusAt(now.Add(90*24*time.Hour), now)
	st.Activation = &ActivationJournal{Phase: "switching", StartedAt: now.Add(-time.Hour)}

	ds := Diagnose(st, now)
	if Worst(ds) != SeverityError {
		t.Fatalf("severity = %v", Worst(ds))
	}
	joined := ""
	for _, d := range ds {
		joined += d.Summary + d.Action
	}
	if !strings.Contains(joined, "切替が未完了") || !strings.Contains(joined, "azdo-pat recover") {
		t.Fatalf("activation not actionable: %s", joined)
	}

	// A terminal journal must not raise a finding.
	st.Activation = &ActivationJournal{Phase: "completed", StartedAt: now.Add(-time.Hour)}
	if got := Worst(Diagnose(st, now)); got != SeverityOK {
		t.Fatalf("completed activation reported as %v", got)
	}
}

// TestStatusLineIsSingleLineAndBounded guards the systemd Status= contract: one
// line, within the length systemd prints without scrolling.
func TestStatusLineIsSingleLineAndBounded(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	st := statusAt(now.Add(-24*time.Hour), now)
	st.Activation = &ActivationJournal{Phase: "switching", StartedAt: now}
	st.Generation = strings.Repeat("g", 200)

	line := StatusLine(Diagnose(st, now))
	if strings.Contains(line, "\n") {
		t.Fatalf("status line must not contain a newline: %q", line)
	}
	if n := len([]rune(line)); n > SystemdStatusLimit+1 {
		t.Fatalf("status line is %d runes, limit %d: %q", n, SystemdStatusLimit, line)
	}
	if !strings.Contains(line, "PAT error") {
		t.Fatalf("status line does not lead with the state: %q", line)
	}
	if !strings.Contains(line, "→") {
		t.Fatalf("status line does not include an action: %q", line)
	}
}

// TestStatusLineHealthy shows the short form used when nothing needs doing.
func TestStatusLineHealthy(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	line := StatusLine(Diagnose(statusAt(now.Add(60*24*time.Hour), now), now))
	if !strings.Contains(line, "PAT ok") || strings.Contains(line, "→") {
		t.Fatalf("healthy status line = %q", line)
	}
}

// TestTruncateRunes keeps the ellipsis inside the limit and never splits a
// multi-byte character.
func TestTruncateRunes(t *testing.T) {
	if got := TruncateRunes("あいうえお", 3); got != "あい…" {
		t.Fatalf("truncate = %q", got)
	}
	if got := TruncateRunes("abc", 10); got != "abc" {
		t.Fatalf("short string changed: %q", got)
	}
	if got := TruncateRunes("abc", 0); got != "abc" {
		t.Fatalf("zero limit must not truncate: %q", got)
	}
}

// TestNotifySystemdWithoutSocketIsNoop keeps hand-started runs working.
func TestNotifySystemdWithoutSocketIsNoop(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	if err := NotifySystemd("READY=1"); err != nil {
		t.Fatalf("expected a no-op without NOTIFY_SOCKET: %v", err)
	}
}

// TestDiagnoseFileMissingMetadataReportsRegistration checks that an absent
// metadata file is an actionable finding rather than an I/O error.
func TestDiagnoseFileMissingMetadataReportsRegistration(t *testing.T) {
	ds := DiagnoseFile(t.TempDir()+"/nope/metadata.json", time.Now())
	if Worst(ds) != SeverityError {
		t.Fatalf("severity = %v", Worst(ds))
	}
	if !strings.Contains(ds[0].Action, "azdo-pat register") {
		t.Fatalf("action = %q", ds[0].Action)
	}
}
