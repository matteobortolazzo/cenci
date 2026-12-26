package capacity

import (
	"encoding/json"
	"errors"
	"time"
)

const (
	quotaFileName = "daily-quota.json"
	quotaSchema   = 1
	dayLayout     = "2006-01-02"
	// maxUsed bounds a stored count, so a hand-edited file cannot overflow the
	// increment.
	maxUsed = 1_000_000_000
)

// ErrQuotaImported means the daily quota moved into the capacity ledger, so
// this counter no longer reads or records it.
var ErrQuotaImported = errors.New("the daily quota now lives in the capacity ledger")

// DailyQuota counts dispatch launches per local calendar day in the capacity
// store. The count is persisted, so it survives restarts and is shared by every
// process using the same directory. The clock is passed to every call.
//
// A stored date other than today's reads as 0 used, whether it is earlier or
// later (after a clock change). A file the store cannot read with certainty is
// an error and is never reset or overwritten. Once the capacity ledger says it
// imported this count, every read and record is ErrQuotaImported.
// Since #2052 production reads the count through Ledger.DailyUsed, not this type.
type DailyQuota struct {
	store *Store
}

// NewDailyQuota returns a counter over the capacity directory dir (see Dir).
func NewDailyQuota(dir string) *DailyQuota {
	return &DailyQuota{store: NewStore(dir)}
}

// day is the local calendar date of now.
func day(now time.Time) string { return now.In(time.Local).Format(dayLayout) }

// validDay reports whether s is a calendar date in dayLayout.
func validDay(s string) bool {
	parsed, err := time.Parse(dayLayout, s)
	return err == nil && parsed.Format(dayLayout) == s
}

// quotaState is the persisted file: {"schema":1,"date":"YYYY-MM-DD","used":N}.
type quotaState struct {
	Schema int    `json:"schema"`
	Date   string `json:"date"`
	Used   int    `json:"used"`
}

// decodeQuota decodes strictly: exact key names, exactly the three keys, one
// JSON object and nothing after it. A schema other than 1 is reported as
// unknown before the other keys are looked at, since a newer schema may have
// different ones.
func decodeQuota(data []byte) (quotaState, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return quotaState{}, ErrCorrupt
	}
	// json.Unmarshal of null into a value is a silent no-op, so a null would read
	// as the zero value and the next Record would overwrite it: a null is corrupt
	// for every key.
	rawSchema, ok := fields["schema"]
	if !ok || string(rawSchema) == "null" {
		return quotaState{}, ErrCorrupt
	}
	var schema int
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		return quotaState{}, ErrCorrupt
	}
	if schema != quotaSchema {
		return quotaState{}, ErrUnknownSchema
	}
	if len(fields) != 3 {
		return quotaState{}, ErrCorrupt
	}
	for _, raw := range fields {
		if string(raw) == "null" {
			return quotaState{}, ErrCorrupt
		}
	}
	st := quotaState{Schema: schema}
	if err := json.Unmarshal(fields["date"], &st.Date); err != nil {
		return quotaState{}, ErrCorrupt
	}
	if !validDay(st.Date) {
		return quotaState{}, ErrCorrupt
	}
	if err := json.Unmarshal(fields["used"], &st.Used); err != nil || st.Used < 0 || st.Used > maxUsed {
		return quotaState{}, ErrCorrupt
	}
	return st, nil
}

// load reads the persisted state. An absent file is the zero state.
func (q *DailyQuota) load() (quotaState, error) {
	if q.imported() {
		return quotaState{}, ErrQuotaImported
	}
	data, exists, err := q.store.ReadFile(quotaFileName)
	if err != nil || !exists {
		return quotaState{}, err
	}
	return decodeQuota(data)
}

// imported reports whether the capacity ledger says it holds the quota now. An
// unreadable ledger reads as no: admission already refuses everything then and
// reports its own reason.
func (q *DailyQuota) imported() bool {
	st, err := (&Ledger{store: q.store}).read()
	return err == nil && st.Quota.Imported
}

// importCount is today's count in daily-quota.json, for the ledger's one-time
// import. It takes no lock (the caller holds the store's) and, like the ledger,
// requires a file only the current user can write.
func importCount(s *Store, now time.Time) (int, error) {
	data, exists, err := s.readFile(quotaFileName, maxFileBytes, true)
	if err != nil || !exists {
		return 0, err
	}
	st, err := decodeQuota(data)
	if err != nil {
		return 0, err
	}
	return usedOn(st, day(now)), nil
}

func usedOn(st quotaState, today string) int {
	if st.Date != today {
		return 0
	}
	return st.Used
}

// DailyUsed returns the daily-quota units used on now's local day as the next
// charging Admit will count them: the ledger's count once daily-quota.json is
// imported, and that file's (under the import's ownership check) before. It takes
// no lock and creates nothing, so it is advisory: Admit decides.
func (l *Ledger) DailyUsed(now time.Time) (int, error) {
	st, err := l.read()
	if err != nil {
		return 0, err
	}
	if st.Quota.Imported {
		return st.Quota.UsedOn(now), nil
	}
	return importCount(l.store, now)
}

// Used returns how many launches were recorded on now's local day. It reads
// under the store lock and reads 0 from an absent store or file. It never creates
// the store directory or the data file, but when the data file exists and `.lock`
// has gone missing it recreates `.lock` (an empty file): reading an existing file
// without the lock would race a writer's read-modify-write.
func (q *DailyQuota) Used(now time.Time) (int, error) {
	var used int
	err := q.store.withReadLock(quotaFileName, func() error {
		st, err := q.load()
		used = usedOn(st, day(now))
		return err
	})
	if err != nil {
		return 0, err
	}
	return used, nil
}

// Peek is Used without the lock: it never blocks, never creates anything and
// reads 0 from an absent store or file. A write replaces the file atomically,
// so it sees either the old or the new count.
func (q *DailyQuota) Peek(now time.Time) (int, error) {
	st, err := q.load()
	if err != nil {
		return 0, err
	}
	return usedOn(st, day(now)), nil
}

// Record counts one launch on now's local day. It is RecordN(now, 1).
func (q *DailyQuota) Record(now time.Time) error {
	return q.RecordN(now, 1)
}

// RecordN counts n launches on now's local day in one locked read-modify-write,
// so concurrent recorders in any process lose no launch and a failure never
// leaves part of the n recorded. A stored date other than today restarts the
// count at n; the count saturates at maxUsed. An n below 1 returns nil before
// the lock is taken, so it creates and writes nothing. An unreadable file is an
// error and is left untouched.
func (q *DailyQuota) RecordN(now time.Time, n int) error {
	if n < 1 {
		return nil
	}
	today := day(now)
	return q.store.WithLock(func() error {
		st, err := q.load()
		if err != nil {
			return err
		}
		used := usedOn(st, today)
		if n > maxUsed-used {
			used = maxUsed
		} else {
			used += n
		}
		out, err := json.Marshal(quotaState{Schema: quotaSchema, Date: today, Used: used})
		if err != nil {
			return ErrIO
		}
		return q.store.WriteFile(quotaFileName, append(out, '\n'))
	})
}
