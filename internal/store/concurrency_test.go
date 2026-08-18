package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/model"
)

func TestConcurrentWritersAllSucceed(t *testing.T) {
	st := openTemp(t)
	var wg sync.WaitGroup
	errCh := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		i := i
		go func() {
			defer wg.Done()
			f := finding("r", fmt.Sprintf("f%d.go", i), fmt.Sprintf("x%d", i), i+1, model.SeverityInfo)
			pf := published(f, "p", 1, "sha")
			pf.NoteID = i + 1
			pf.DiscussionID = fmt.Sprintf("d%d", i)
			errCh <- st.RecordPublished(ctx(), pf)
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent RecordPublished: %v", err)
		}
	}
	all, err := st.PublishedFor(ctx(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 10 {
		t.Fatalf("rows = %d, want 10 distinct fingerprints", len(all))
	}
}

func TestDecideAndClaimConcurrentExactlyOnePost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	bootstrap := openPath(t, path)
	if err := bootstrap.Close(); err != nil {
		t.Fatal(err)
	}

	a := finding("r1", "a.go", "x = 1", 4, model.SeverityMajor)
	b := finding("r2", "b.go", "y = 2", 8, model.SeverityMinor)
	in := DecideInput{ProjectPath: "p", MRIID: 9, HeadSHA: "h", Findings: []model.Finding{a, b}}

	var posts sync.Map
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := Open(path)
			if err != nil {
				errCh <- err
				return
			}
			defer st.Close()
			decs, err := st.DecideAndClaim(context.Background(), in)
			if err != nil {
				errCh <- err
				return
			}
			for _, d := range decs {
				if d.Action == ActionPost {
					n, _ := posts.LoadOrStore(d.Finding.Fingerprint, new(atomic.Int32))
					n.(*atomic.Int32).Add(1)
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent DecideAndClaim: %v", err)
		}
	}
	for _, f := range []model.Finding{a, b} {
		v, ok := posts.Load(f.Fingerprint)
		if !ok {
			t.Errorf("fingerprint %s: no post from either run", f.Fingerprint)
			continue
		}
		if n := v.(*atomic.Int32).Load(); n != 1 {
			t.Errorf("fingerprint %s: %d posts, want exactly 1", f.Fingerprint, n)
		}
	}
}

func TestSQLITEBusySurfacedUnderHeldWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	ms := config.Duration(time.Millisecond)
	blocked := openCfg(t, config.Store{Path: path, BusyTimeout: &ms})

	locker, err := sql.Open("sqlite", fileDSN(path, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	if _, err := locker.Exec(`BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}

	_, err = blocked.StartRun(ctx(), Run{ProjectPath: "p", MRIID: 1, HeadSHA: "h"})
	if err == nil {
		t.Fatal("expected SQLITE_BUSY while another connection holds IMMEDIATE")
	}
	if !isBusy(err) && !strings.Contains(strings.ToLower(err.Error()), "busy") {
		t.Errorf("error %q is not a busy/lock error", err)
	}
	if _, err := locker.Exec(`ROLLBACK`); err != nil {
		t.Fatal(err)
	}
}

func isBusy(err error) bool {
	for err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "busy") {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}
