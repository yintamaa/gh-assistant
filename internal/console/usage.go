package console

import (
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/usage"
)

// usageMinAge is how often a request may rescan the session logs; requests
// in between get the index as it is.
const usageMinAge = 30 * time.Second

// usageCache serialises refreshes and remembers the last machine-wide
// figure for the Board.
type usageCache struct {
	// refresh serialises reports; mu guards the figure the Board reads, so
	// a long first scan never holds up the overview.
	refresh  sync.Mutex
	mu       sync.Mutex
	today    int64
	have     bool
	computed time.Time
}

// usageBadge is the small usage figure on the Board.
type usageBadge struct {
	// Own is what gh-assistant's own calls today count against the budget;
	// Limit is budget.perDayTokens.
	Own   int64  `json:"own"`
	Limit int64  `json:"limit"`
	State string `json:"state"`
	// Machine is every agent on the machine today, from the last usage
	// report (-1 until the Usage page or `usage` has been read once).
	Machine int64 `json:"machine"`
}

func (s *Server) usageBadge() usageBadge {
	b := usageBadge{Machine: -1, State: "ok"}
	jobs, _ := s.store().List()
	now := s.opt.Now()
	var budget config.Budget
	if cfg, err := s.loadConfig(); err == nil {
		budget = cfg.Config.Budget
	}
	b.Own, b.Limit = usage.OwnDay(jobs, now.Local(), budget).Total, budget.PerDayTokens
	switch {
	case b.Limit > 0 && b.Own >= b.Limit:
		b.State = "over"
	case b.Limit > 0 && b.Own*5 >= b.Limit*4:
		b.State = "near"
	}
	s.usage.mu.Lock()
	// A figure from another day is not today's.
	if s.usage.have && s.usage.computed.Local().Format("2006-01-02") == now.Local().Format("2006-01-02") {
		b.Machine = s.usage.today
	}
	s.usage.mu.Unlock()
	return b
}

func (s *Server) usageReport(w http.ResponseWriter, r *http.Request) error {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 90 {
			return statusErr(http.StatusBadRequest, "days must be a number from 1 to 90")
		}
		days = n
	}
	scope := usage.ScopeAll
	if vs, ok := r.URL.Query()["scope"]; ok {
		v := vs[0]
		if len(vs) > 1 || !usage.ValidScope(v) {
			return statusErr(http.StatusBadRequest, "scope must be all or own")
		}
		scope = v
	}
	cfg, _ := s.loadConfig()
	s.usage.refresh.Lock()
	now := s.opt.Now()
	rep, err := usage.Collect(s.opt.Home, cfg, days, scope, usageMinAge, now)
	s.usage.refresh.Unlock()
	if err != nil {
		return err
	}
	for i := range rep.Sources {
		rep.Sources[i].Dir = s.short(rep.Sources[i].Dir)
	}
	if h := s.opt.UserHome; h != "" {
		for i, e := range rep.Stats.Errors {
			rep.Stats.Errors[i] = strings.ReplaceAll(e, h+string(filepath.Separator), "~"+string(filepath.Separator))
		}
	}
	// Only the machine-wide report knows every agent's figure for the Board.
	if scope == usage.ScopeAll {
		s.usage.mu.Lock()
		s.usage.today, s.usage.have, s.usage.computed = rep.Totals.Today.Total(), true, now
		s.usage.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, rep)
	return nil
}
