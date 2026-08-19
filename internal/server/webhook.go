package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const maxBodyBytes = 1 << 20

const maxProjectPath = 255

const dedupWindow = 2 * time.Minute

func tokenEqual(got, want []byte) bool {
	// Hash both sides so ConstantTimeCompare always runs on equal-length
	// digests. A length mismatch in subtle.ConstantTimeCompare returns
	// immediately and would otherwise leak the secret's length.
	gotSum := sha256.Sum256(got)
	wantSum := sha256.Sum256(want)
	return subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) == 1
}

type webhookEvent struct {
	ObjectKind string `json:"object_kind"`
	Project    struct {
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	ObjectAttributes struct {
		IID        onceInt `json:"iid"`
		Action     string  `json:"action"`
		LastCommit struct {
			ID string `json:"id"`
		} `json:"last_commit"`
	} `json:"object_attributes"`
}

// onceInt rejects duplicate JSON keys. encoding/json keeps the last
// occurrence; a hostile {"iid":0,"iid":7} would otherwise skip the
// non-positive iid check.
type onceInt struct {
	v   int
	set bool
}

func (o *onceInt) UnmarshalJSON(b []byte) error {
	if o.set {
		return fmt.Errorf("duplicate iid")
	}
	var v int
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.v = v
	o.set = true
	return nil
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	got := []byte(r.Header.Get("X-Gitlab-Token"))
	if !tokenEqual(got, s.secret) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "unauthorized\n")
		return
	}
	if r.ContentLength > maxBodyBytes {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var ev webhookEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if ev.ObjectKind != "merge_request" {
		w.WriteHeader(http.StatusOK)
		return
	}
	project := ev.Project.PathWithNamespace
	iid := ev.ObjectAttributes.IID.v
	if !validProjectPath(project) || iid <= 0 {
		http.Error(w, "invalid merge request", http.StatusBadRequest)
		return
	}
	action := ev.ObjectAttributes.Action
	sha := ev.ObjectAttributes.LastCommit.ID
	j := job{project: project, iid: iid, sha: sha}
	switch action {
	case "open", "update", "reopen":
		j.kind = jobReview
		s.enqueue(w, j)
	case "close", "merge":
		j.kind = jobClose
		s.enqueue(w, j)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `{"version":%q}`, s.version)
}

func validProjectPath(p string) bool {
	if p == "" || len(p) > maxProjectPath || !utf8.ValidString(p) {
		return false
	}
	if strings.Contains(p, "..") || strings.Contains(p, "://") || strings.Contains(p, `\`) {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if !validProjectSegment(seg) {
			return false
		}
	}
	return true
}

func validProjectSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for i, c := range seg {
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-'
		if !ok {
			return false
		}
		if i == 0 && (c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
