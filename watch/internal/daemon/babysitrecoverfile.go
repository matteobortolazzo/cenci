package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// The host-private babysit recovery summary (#1937). The broadcast socket directory is
// mounted into every sandbox, so the snapshot carries the recovery counts only and the
// full summary, entries included, goes to a file only host `cenci status` reads. It sits
// in its own directory beside capacity.Dir(), built over capacity.NewStore like
// refinerun.Dir(): a 0700 directory, temp+rename 0600 writes, no symlink followed, and a
// read that needs a file the current user controls. It is not in the babysit state
// directory, which babysit.List reads file by file.
//
// The file is {"schema":1,"summary":<the babysitRecovery object>}. Every error is
// path-free.

const (
	babysitRecoveryFile   = "summary.json"
	babysitRecoverySchema = 1
)

type babysitRecoveryDoc struct {
	Schema  int                   `json:"schema"`
	Summary watch.BabysitRecovery `json:"summary"`
}

// BabysitRecoveryDir is the host-private directory of the full babysit recovery summary,
// beside capacity.Dir(); "" when the state directory does not resolve.
func BabysitRecoveryDir() string {
	c := capacity.Dir()
	if c == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(c), "babysit-recovery")
}

// writeBabysitRecoveryFile replaces the summary file in dir with s.
func writeBabysitRecoveryFile(dir string, s *watch.BabysitRecovery) error {
	data, err := json.Marshal(babysitRecoveryDoc{Schema: babysitRecoverySchema, Summary: *s})
	if err != nil {
		return capacity.ErrIO
	}
	return capacity.NewStore(dir).WriteFile(babysitRecoveryFile, data)
}

// ReadBabysitRecoveryFile reads the summary file in dir: the summary, whether a file
// exists and a path-free error. An absent directory or file is (zero, false, nil); an
// unresolved directory, an untrusted, unreadable, corrupt or unknown-schema file is an
// error with the zero summary.
func ReadBabysitRecoveryFile(dir string) (watch.BabysitRecovery, bool, error) {
	data, exists, err := capacity.NewStore(dir).ReadLedgerFile(babysitRecoveryFile)
	if err != nil {
		return watch.BabysitRecovery{}, exists, err
	}
	if !exists {
		return watch.BabysitRecovery{}, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var doc babysitRecoveryDoc
	if dec.Decode(&doc) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return watch.BabysitRecovery{}, true, capacity.ErrCorrupt
	}
	if doc.Schema != babysitRecoverySchema {
		return watch.BabysitRecovery{}, true, capacity.ErrUnknownSchema
	}
	return doc.Summary, true, nil
}
