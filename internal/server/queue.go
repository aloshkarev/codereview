package server

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

type jobKind int

const (
	jobReview jobKind = iota
	jobClose
)

type job struct {
	kind    jobKind
	project string
	iid     int
	sha     string
}

type mrKey struct {
	project string
	iid     int
}

func (j job) key() mrKey {
	return mrKey{project: j.project, iid: j.iid}
}

func (j job) dedupKey() string {
	return fmt.Sprintf("%s!%d!%s", j.project, j.iid, j.sha)
}

type mrSlot struct {
	busy    bool
	sending bool
	pending *job
}

func (s *Server) enqueue(w http.ResponseWriter, j job) {
	now := time.Now()
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if j.kind == jobReview && j.sha != "" {
		s.expireDedupLocked(now)
		if exp, ok := s.dedup[j.dedupKey()]; ok && now.Before(exp) {
			s.mu.Unlock()
			w.WriteHeader(200)
			return
		}
		s.dedup[j.dedupKey()] = now.Add(dedupWindow)
	}
	k := j.key()
	for {
		slot := s.slotLocked(k)
		if !slot.sending {
			break
		}
		s.enqueueWait.Wait()
		if s.stopping {
			s.mu.Unlock()
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	slot := s.slotLocked(k)
	if slot.busy {
		slot.pending = &j
		s.mu.Unlock()
		w.WriteHeader(200)
		return
	}
	slot.sending = true
	s.mu.Unlock()

	queued := false
	select {
	case s.queue <- j:
		queued = true
	default:
	}

	s.mu.Lock()
	slot = s.slotLocked(k)
	slot.sending = false
	if queued {
		slot.busy = true
		s.enqueueWait.Broadcast()
		s.mu.Unlock()
		w.WriteHeader(200)
		return
	}
	if j.kind == jobReview && j.sha != "" {
		delete(s.dedup, j.dedupKey())
	}
	if slot.pending == nil && !slot.busy {
		delete(s.slots, k)
	}
	s.enqueueWait.Broadcast()
	s.mu.Unlock()
	s.log.Warn("queue full", "project", j.project, "mr_iid", j.iid)
	http.Error(w, "queue full", http.StatusServiceUnavailable)
}

func (s *Server) slotLocked(k mrKey) *mrSlot {
	st, ok := s.slots[k]
	if !ok {
		st = &mrSlot{}
		s.slots[k] = st
	}
	return st
}

func (s *Server) slotCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.slots)
}

func (s *Server) expireDedupLocked(now time.Time) {
	for k, exp := range s.dedup {
		if now.After(exp) {
			delete(s.dedup, k)
		}
	}
}

func (s *Server) worker() {
	defer s.workers.Done()
	for j := range s.queue {
		s.execute(j)
		s.drainPending(j.key())
	}
}

func (s *Server) drainPending(k mrKey) {
	for {
		s.mu.Lock()
		st, ok := s.slots[k]
		if !ok {
			s.mu.Unlock()
			return
		}
		for st.sending {
			s.enqueueWait.Wait()
			st, ok = s.slots[k]
			if !ok {
				s.mu.Unlock()
				return
			}
		}
		if st.pending == nil {
			delete(s.slots, k)
			s.mu.Unlock()
			return
		}
		next := *st.pending
		st.pending = nil
		s.mu.Unlock()
		s.execute(next)
	}
}

func (s *Server) execute(j job) {
	s.noteInFlight(j, 1)
	defer s.noteInFlight(j, -1)
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Error("job panicked", "project", j.project, "mr_iid", j.iid)
		}
	}()
	ctx, cancel := context.WithTimeout(s.jobParent, s.cfg.JobTimeout)
	defer cancel()
	switch j.kind {
	case jobClose:
		s.handleClose(ctx, j)
	default:
		s.handleReview(ctx, j)
	}
}

func (s *Server) noteInFlight(j job, delta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.inFlight[j.key()] + delta
	if n <= 0 {
		delete(s.inFlight, j.key())
		return
	}
	s.inFlight[j.key()] = n
}

func (s *Server) inFlightSnapshotLocked() []job {
	out := make([]job, 0, len(s.inFlight))
	for k := range s.inFlight {
		out = append(out, job{project: k.project, iid: k.iid})
	}
	return out
}

func (s *Server) handleReview(ctx context.Context, j job) {
	if s.store != nil {
		if err := s.store.MarkOpen(ctx, j.project, j.iid); err != nil {
			s.log.Error("mark open", "project", j.project, "mr_iid", j.iid, "err", err)
		}
	}
	if s.runner == nil {
		return
	}
	if err := s.runner(ctx, j.project, j.iid); err != nil {
		s.log.Error("review failed", "project", j.project, "mr_iid", j.iid, "err", err)
	}
}

func (s *Server) handleClose(ctx context.Context, j job) {
	if s.store == nil {
		return
	}
	if err := s.store.MarkClosed(ctx, j.project, j.iid); err != nil {
		s.log.Error("mark closed", "project", j.project, "mr_iid", j.iid, "err", err)
		return
	}
	pruneCtx, cancel := context.WithTimeout(ctx, s.pruneBudget())
	defer cancel()
	if _, err := s.store.PruneExpiredVerified(pruneCtx, s.cfg.MRStateLookup); err != nil {
		s.log.Error("prune expired", "project", j.project, "mr_iid", j.iid, "err", err)
	}
}
