package pat

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

// LoadedCredential binds a random generation identifier to the very same
// credential bytes as the PAT. It must never be logged or formatted.
type LoadedCredential struct {
	Token      string `json:"-"`
	Generation string `json:"generation,omitempty"`
}

type credentialEnvelope struct {
	Version    int    `json:"schema_version"`
	Generation string `json:"generation"`
	PAT        string `json:"pat"`
}

func decodeCredential(b []byte) (LoadedCredential, error) {
	b = bytes.TrimSpace(b)
	c := LoadedCredential{}
	if len(b) > 0 && b[0] == '{' {
		var e credentialEnvelope
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if dec.Decode(&e) != nil || e.Version != 2 || !validID(e.Generation) || dec.Decode(new(any)) != io.EOF {
			return c, errors.New("invalid PAT credential envelope")
		}
		c.Token = e.PAT
		c.Generation = e.Generation
	} else {
		c.Token = string(b)
	}
	if len(c.Token) < 8 || len(c.Token) > 1024 || strings.ContainsAny(c.Token, " \t\r\n\x00") {
		return LoadedCredential{}, errors.New("invalid PAT credential")
	}
	return c, nil
}

func ReadLoadedCredential(path string) (LoadedCredential, error) {
	f, err := os.Open(path)
	if err != nil {
		return LoadedCredential{}, errors.New("cannot read PAT credential")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 2049))
	defer clear(b)
	if err != nil || len(b) > 2048 {
		return LoadedCredential{}, errors.New("invalid PAT credential")
	}
	return decodeCredential(b)
}

// ReadCredential remains compatible with raw PAT and version 2 credentials.
func ReadCredential(path string) (string, error) {
	c, err := ReadLoadedCredential(path)
	return c.Token, err
}
