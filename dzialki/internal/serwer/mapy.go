package serwer

import (
	"errors"
	"io/fs"
	"log"
	"sync"

	"github.com/mjasion/balena-home/dzialki/internal/mapy"
)

// maps hands out the current mapy.db and switches to a new file as soon as an
// import has replaced it. Requests already running keep the file they started with.
type maps struct {
	path string
	mu   sync.Mutex
	cur  *handle
}

type handle struct {
	db    *mapy.DB
	refs  int
	stale bool
}

var errNoMap = errors.New("baza map jest pusta: na urządzeniu trzeba uruchomić „dzialki import”. Zapisane ustalenia MPZP i analizy działają bez niej")

func (m *maps) acquire() (*mapy.DB, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil || !m.cur.db.Current(m.path) {
		db, err := mapy.Open(m.path)
		switch {
		case err == nil:
			if old := m.cur; old != nil {
				old.stale = true
				old.closeIfUnused()
			}
			m.cur = &handle{db: db}
		case m.cur != nil:
			log.Print("nowej bazy map nie da się otworzyć, zostaje poprzednia: ", err)
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil, errNoMap
		default:
			return nil, nil, err
		}
	}
	h := m.cur
	h.refs++
	return h.db, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		h.refs--
		h.closeIfUnused()
	}, nil
}

func (h *handle) closeIfUnused() {
	if h.stale && h.refs == 0 {
		h.db.Close()
	}
}
