// Package pat manages local encrypted PAT generations. It never issues or
// revokes Azure DevOps tokens; expiration is supplied by the operator.
package pat

import (
	"encoding/json"
	"errors"
	"os"
	"time"
)

// Metadata contains no token or token-derived identifier.
type Metadata struct {
	SchemaVersion int       `json:"schema_version,omitempty"`
	Generation    string    `json:"generation,omitempty"`
	RegisteredAt  time.Time `json:"registered_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// Status is safe to expose through MCP. Expiration is operator supplied,
// and does not prove that a PAT has not been revoked remotely.
type Status struct {
	Managed bool `json:"managed"`
	Metadata
	State             string             `json:"state"`
	DaysRemaining     int                `json:"days_remaining"`
	ExpirationSource  string             `json:"expiration_source"`
	LoadedGeneration  string             `json:"loaded_generation,omitempty"`
	GenerationMatches *bool              `json:"generation_matches,omitempty"`
	RemoteVerifiedAt  *time.Time         `json:"remote_verified_at,omitempty"`
	Activation        *ActivationJournal `json:"activation,omitempty"`
}

func ReadStatus(path string, now time.Time) (Status, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Status{}, errors.New("PAT metadata is unavailable")
	}
	var m Metadata
	if json.Unmarshal(b, &m) != nil || m.RegisteredAt.IsZero() || m.ExpiresAt.IsZero() {
		return Status{}, errors.New("invalid PAT metadata")
	}
	if (m.Generation != "" && !validID(m.Generation)) || (m.SchemaVersion != 0 && m.SchemaVersion != 2) {
		return Status{}, errors.New("invalid PAT metadata identity")
	}
	d := m.ExpiresAt.Sub(now)
	s := Status{Managed: true, Metadata: m, State: "valid", DaysRemaining: int(d.Hours() / 24), ExpirationSource: "operator"}
	if d <= 0 {
		s.State = "expired"
	} else if d <= 14*24*time.Hour {
		s.State = "expiring"
	}
	return s, nil
}
