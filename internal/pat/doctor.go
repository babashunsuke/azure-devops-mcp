package pat

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Severity levels for a diagnosis. A level of SeverityOK means no action is
// required; every other level is worth showing to the operator.
type Severity int

const (
	SeverityOK Severity = iota
	SeverityWarning
	SeverityError
)

// String renders the severity as a short, stable word.
func (s Severity) String() string {
	switch s {
	case SeverityWarning:
		return "warning"
	case SeverityError:
		return "error"
	default:
		return "ok"
	}
}

// Diagnosis is a single operator-facing finding: what is wrong and what to do.
type Diagnosis struct {
	Severity Severity
	// Summary is one line describing the condition.
	Summary string
	// Action tells the operator what to do next. Empty when none is needed.
	Action string
}

// Worst returns the highest severity among the given diagnoses. A diagnosis
// list with no entries is treated as OK.
func Worst(ds []Diagnosis) Severity {
	worst := SeverityOK
	for _, d := range ds {
		if d.Severity > worst {
			worst = d.Severity
		}
	}
	return worst
}

// NeedsAttention reports whether any finding requires operator action.
func NeedsAttention(ds []Diagnosis) bool { return Worst(ds) != SeverityOK }

// Diagnose turns a PAT status into operator-facing findings.
//
// The wording is deliberate: every actionable finding names the exact command
// an operator should run. `systemctl status` shows the result through the
// unit's Status= line (see cmd/azdo-pat's --systemd-status mode).
//
// expiresWarningDays and expiresErrorDays mirror the thresholds used by Check
// so operators see the same numbers wherever they look.
func Diagnose(s Status, now time.Time) []Diagnosis {
	const (
		expiresWarningDays = 14
		expiresErrorDays   = 3
	)

	if !s.Managed {
		return []Diagnosis{{
			Severity: SeverityError,
			Summary:  "PAT が未設定です（登録されたメタデータがありません）",
			Action:   "sudo azdo-pat register -expires '<期限をRFC3339で指定>' を実行してください",
		}}
	}

	remaining := s.ExpiresAt.Sub(now)

	var out []Diagnosis
	switch {
	case remaining <= 0:
		out = append(out, Diagnosis{
			Severity: SeverityError,
			Summary: fmt.Sprintf(
				"PAT の有効期限が切れています（期限 %s、%d 日前に超過）",
				s.ExpiresAt.UTC().Format("2006-01-02"), int(-remaining.Hours()/24)),
			Action: "新しい PAT を発行して sudo azdo-pat update --activate -expires '<新しい期限>' を実行してください",
		})
	case remaining <= expiresErrorDays*24*time.Hour:
		out = append(out, Diagnosis{
			Severity: SeverityError,
			Summary: fmt.Sprintf(
				"PAT の有効期限が迫っています（残り %d 日、期限 %s）",
				int(remaining.Hours()/24), s.ExpiresAt.UTC().Format("2006-01-02")),
			Action: "新しい PAT を発行して sudo azdo-pat update --activate -expires '<新しい期限>' を今すぐ実行してください",
		})
	case remaining <= expiresWarningDays*24*time.Hour:
		out = append(out, Diagnosis{
			Severity: SeverityWarning,
			Summary: fmt.Sprintf(
				"PAT の有効期限が近づいています（残り %d 日、期限 %s）",
				int(remaining.Hours()/24), s.ExpiresAt.UTC().Format("2006-01-02")),
			Action: "新しい PAT を発行して sudo azdo-pat update --activate -expires '<新しい期限>' を実行してください",
		})
	}

	// A generation mismatch means the running service still holds an older
	// PAT than the one registered on disk: the switch did not take effect.
	if s.GenerationMatches != nil && !*s.GenerationMatches {
		out = append(out, Diagnosis{
			Severity: SeverityError,
			Summary: fmt.Sprintf(
				"稼働中のサービスが古い PAT を使い続けています（登録 %s / 稼働 %s）",
				orUnknown(s.Generation), orUnknown(s.LoadedGeneration)),
			Action: "sudo systemctl restart azure-devops-mcp を実行して新しい PAT を反映してください（中断している場合は sudo azdo-pat recover）",
		})
	}

	// An interrupted activation needs an explicit decision from an operator; it
	// never resolves by itself. A journal whose phase is not terminal means the
	// previous run stopped before it could finish.
	if s.Activation != nil && !s.Activation.terminal() {
		out = append(out, Diagnosis{
			Severity: SeverityError,
			Summary: fmt.Sprintf(
				"PAT の切替が未完了です（フェーズ %s、開始 %s）",
				s.Activation.Phase, s.Activation.StartedAt.UTC().Format("2006-01-02 15:04")),
			Action: "sudo azdo-pat status で詳細を確認し、sudo azdo-pat recover または sudo azdo-pat rollback を実行してください",
		})
	}

	if len(out) == 0 {
		out = append(out, Diagnosis{
			Severity: SeverityOK,
			Summary: fmt.Sprintf(
				"PAT は正常です（残り %d 日、期限 %s）",
				int(remaining.Hours()/24), s.ExpiresAt.UTC().Format("2006-01-02")),
		})
	}
	return out
}

func orUnknown(s string) string {
	if s == "" {
		return "不明"
	}
	return s
}

// StatusLine renders the findings as a single line for systemd's Status= text.
//
// systemd shows one line, so the most severe finding comes first and the rest
// are counted. The result is truncated to SystemdStatusLimit runes.
func StatusLine(ds []Diagnosis) string {
	const separator = " / "

	first := ""
	if len(ds) > 0 {
		first = ds[0].Summary
	}
	parts := []string{fmt.Sprintf("PAT %s: %s", Worst(ds), first)}
	if len(ds) > 1 {
		parts = append(parts, fmt.Sprintf("他 %d 件", len(ds)-1))
	}
	// put the first actionable hint on the same line
	for _, d := range ds {
		if d.Action != "" {
			parts = append(parts, "→ "+d.Action)
			break
		}
	}
	line := strings.Join(parts, separator)
	return TruncateRunes(line, SystemdStatusLimit)
}

// SystemdStatusLimit is the number of runes systemd prints for Status= before
// wrapping. Keeping the hint inside this bound makes it visible without
// scrolling.
const SystemdStatusLimit = 240

// TruncateRunes shortens s to at most limit runes, appending an ellipsis when
// it had to cut.
func TruncateRunes(s string, limit int) string {
	if limit <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	if limit <= 1 {
		return string(r[:limit])
	}
	return string(r[:limit-1]) + "…"
}

// DiagnoseFile reads the status metadata and diagnoses it. A missing metadata
// file means the PAT was never registered with azdo-pat; that is reported as
// an actionable error instead of a failure to read.
func DiagnoseFile(path string, now time.Time) []Diagnosis {
	// Check the file directly: ReadStatus maps every read failure to a generic
	// message, so an absent file would otherwise look like corruption.
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		return []Diagnosis{{
			Severity: SeverityError,
			Summary:  "PAT が未設定です（メタデータファイルがありません）",
			Action:   "sudo azdo-pat register -expires '<期限をRFC3339で指定>' を実行してください",
		}}
	}
	s, err := ReadStatus(path, now)
	if err != nil {
		return []Diagnosis{{
			Severity: SeverityError,
			Summary:  "PAT の状態を読み取れません: " + err.Error(),
			Action:   "sudo azdo-pat status で詳細を確認してください",
		}}
	}
	return Diagnose(s, now)
}
