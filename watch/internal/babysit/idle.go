package babysit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// RequireIdle prints a positive, host-only snapshot for a draft handoff. A
// normal status can report "stopped" for a stale or refused arm, or echo the
// requested repository for a state belonging to another repo. Neither proves
// this PR is idle. No error path emits a status object.
func RequireIdle(pr string) error {
	if os.Getenv("CENCI_SANDBOX") != "" {
		return errors.New("--require-idle is available on the host only")
	}
	repo, err := repository()
	if err != nil {
		return fmt.Errorf("cannot verify the host repository for --require-idle: %w", err)
	}
	pr = strings.TrimPrefix(pr, "#")
	name, n, err := supervisionKey(repo, pr)
	if err != nil {
		return errors.New("invalid repository or PR for --require-idle")
	}
	dir, err := stateDir("")
	if err != nil || !filepath.IsAbs(dir) {
		return errors.New("cannot verify the host state directory for --require-idle")
	}

	path := filepath.Join(dir, name)
	hasState, err := stoppedOrAbsent(path, repo, pr)
	if err != nil {
		return err
	}
	// Read the generation after the state. An arm publishes its request
	// before starting the supervisor, which later takes the state lock.
	rec, hasRecord, err := openSupervision(dir).readRecordWith(name, repo, n, decodeIdleSupervision)
	if err != nil {
		return fmt.Errorf("cannot verify supervision for PR #%s: %w", pr, mapSupervisionErr(err))
	}
	status := "absent"
	switch {
	case hasRecord && rec.State == supStopped:
		status = "stopped"
	case hasRecord || hasState:
		return fmt.Errorf("PR #%s has no verified stop", pr)
	}
	if err := checkStatusLock(path, pr); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Repo           string `json:"repo"`
		PR             int    `json:"pr"`
		Status         string `json:"status"`
		SupervisorLive bool   `json:"supervisorLive"`
	}{Repo: repo, PR: n, Status: status, SupervisorLive: false})
}

// stoppedOrAbsent reports whether a stopped state is present. Use the
// bounded, no-follow diagnostics read and check the recorded identity and
// schema directly, before any state migration can fill in missing values.
func stoppedOrAbsent(path, repo, pr string) (bool, error) {
	unverified := fmt.Errorf("cannot verify a stopped state for PR #%s", pr)
	if !trustedFile(path) {
		return false, unverified
	}
	data, err := readModeRecord(path, 16<<20)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return false, nil
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s State
	if err != nil || dec.Decode(&s) != nil || dec.Decode(&struct{}{}) != io.EOF || !unambiguousIdleFields(data) ||
		s.SchemaVersion != stateSchemaVersion || s.Repo != repo || s.PR != pr || s.Status != "stopped" ||
		s.PID != 0 || s.RepairWorkerLive || s.RepairPending || s.CapacityWait != nil || !s.NextCheckAt.IsZero() {
		return false, unverified
	}
	return true, nil
}

func decodeIdleSupervision(data []byte) (supervisionRecord, error) {
	rec, err := decodeSupervision(data)
	if err != nil || !unambiguousIdleFields(data) {
		return supervisionRecord{}, errSupervisionUnreadable
	}
	return rec, nil
}

// A typed JSON decode accepts a later "stopped" over an earlier "running"
// and null as a zero PID. Check top-level fields on the same bytes after
// decoding, so neither ambiguity can authorize a handoff.
func unambiguousIdleFields(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		key = strings.ToLower(key)
		var value json.RawMessage
		if err != nil || !ok || seen[key] || dec.Decode(&value) != nil || string(value) == "null" {
			return false
		}
		seen[key] = true
	}
	return true
}
