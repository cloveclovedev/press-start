package settings

import (
	"log/slog"
	"sync"
)

// unreadableKind is the kind of failure that Store reports while the
// settings file is unreadable.
const unreadableKind = "settings file unreadable"

// Reporter takes the start and the end of a failure. A monitor.Reporter is
// one. The monitor package imports this package, so this package declares
// the interface itself.
type Reporter interface {
	Fail(kind, detail string)
	Clear(kind string)
}

// Store reads the settings file again on each call to Current, so a changed
// file is used without a restart. When the file cannot be read, Store keeps
// the last good settings.
type Store struct {
	path   string
	logger *slog.Logger

	mu         sync.Mutex
	last       Settings
	unreadable bool
	reporter   Reporter
}

// NewStore loads the settings file at path once. It returns an error when
// that first load fails, because no good settings exist then.
func NewStore(path string, logger *slog.Logger) (*Store, error) {
	s, err := Load(path)
	if err != nil {
		return nil, err
	}
	return &Store{path: path, logger: logger, last: s}, nil
}

// SetReporter makes the store report each change between readable and
// unreadable to r. A nil r reports nothing.
func (st *Store) SetReporter(r Reporter) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.reporter = r
}

// Current reads the settings file again and returns its settings. When the
// read or the check fails, Current returns the last good settings. It logs
// and reports the failure only when the file changes from readable to
// unreadable, and reports the end when the file is readable again. The
// report names only the known key and the reason, because it leaves the
// home server.
func (st *Store) Current() Settings {
	s, err := Load(st.path)

	st.mu.Lock()
	defer st.mu.Unlock()
	if err != nil {
		if !st.unreadable {
			st.logger.Error("settings unreadable", "path", st.path, "error", err)
			st.unreadable = true
			if st.reporter != nil {
				st.reporter.Fail(unreadableKind, errorDetail(err))
			}
		}
		return st.last
	}
	st.last = s
	if st.unreadable && st.reporter != nil {
		st.reporter.Clear(unreadableKind)
	}
	st.unreadable = false
	return s
}
