package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Ebonhawk3829/kishizu/internal/names"
	"github.com/Ebonhawk3829/kishizu/internal/release"
	"github.com/Ebonhawk3829/kishizu/internal/store"
)

// showFromPath resolves the {id} in the URL to a show.
func (s *Server) showFromPath(r *http.Request) (*store.Show, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, errors.New("bad show id")
	}
	sh, err := s.st.GetShow(id)
	if err != nil {
		return nil, errors.New("no such show")
	}
	return sh, nil
}

// handleNames lists a show's names and what each search last found.
//
// Names are what the user can change; searches are what kishizu sends to
// Nyaa, derived from the names (see names.Searches). Both are shown so a
// name that finds nothing is visible as such.
func (s *Server) handleNames(w http.ResponseWriter, r *http.Request) {
	sh, err := s.showFromPath(r)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	stored, err := s.st.AliasesOf(sh.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	type nameJSON struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	}
	type searchJSON struct {
		Query   string `json:"query"`
		Result  string `json:"result"`
		Checked string `json:"checked,omitempty"`
	}
	canRename, err := s.st.CanRename(sh.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	out := struct {
		Name      string       `json:"name"`
		CanRename bool         `json:"can_rename"`
		Names     []nameJSON   `json:"names"`
		Searches  []searchJSON `json:"searches"`
		Found     string       `json:"found,omitempty"`
	}{Name: sh.CanonicalName, CanRename: canRename, Names: []nameJSON{}, Searches: []searchJSON{}}

	for _, a := range stored {
		for _, n := range names.Clean(a.Name) {
			out.Names = append(out.Names, nameJSON{Name: n, Source: a.Source})
		}
	}
	last := map[string]store.JournalEntry{}
	if es, err := s.st.JournalFor(sh.ID); err == nil {
		for _, e := range es {
			if e.Kind == "search" {
				last[e.Subject] = e
			}
		}
	}
	for _, q := range names.Searches(append([]string{sh.CanonicalName}, sh.Aliases...)) {
		sj := searchJSON{Query: q}
		if e, ok := last[q]; ok {
			sj.Result = e.Detail
			sj.Checked = e.LastAt.Format(time.RFC3339)
		}
		out.Searches = append(out.Searches, sj)
	}
	if e := s.st.JournalEntryFor(sh.ID, "show", store.JournalFound); e != nil {
		out.Found = e.Detail
	}
	writeJSON(w, out)
}

// maxShowName is the longest name a show can be given. The name is used twice
// in every path, <library>/<Show>/<Show> - E01.mkv, and Windows refuses a path
// over 260 characters.
const maxShowName = 100

// handleRename changes what a show is called, and so what its folder will be
// called. Only until its first episode downloads.
func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	sh, err := s.showFromPath(r)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	name := strings.Join(strings.Fields(req.Name), " ")
	if !strings.ContainsFunc(name, func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }) {
		writeErr(w, http.StatusBadRequest, errors.New("type a name"))
		return
	}
	if len(name) > maxShowName {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("that name is too long for a folder: keep it under %d characters", maxShowName))
		return
	}
	// Two shows sharing a folder would file over each other. Compared as
	// folders rather than names: "A: B" and "a b" can be the same one.
	shows, err := s.st.ListShows()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	for _, other := range shows {
		if other.ID != sh.ID && strings.EqualFold(release.Sanitise(other.CanonicalName), release.Sanitise(name)) {
			writeErr(w, http.StatusConflict, fmt.Errorf("another show is already called %s", other.CanonicalName))
			return
		}
	}
	if err := s.st.RenameShow(sh.ID, name); errors.Is(err, store.ErrNamed) {
		writeErr(w, http.StatusConflict, err)
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	log.Printf("rename-show: %s is now %s", sh.CanonicalName, name)
	writeJSON(w, map[string]any{"id": sh.ID, "name": name})
}

// handleAddName adds a name the user typed.
func (s *Server) handleAddName(w http.ResponseWriter, r *http.Request) {
	sh, err := s.showFromPath(r)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	n := strings.TrimSpace(req.Name)
	if len(strings.ReplaceAll(n, " ", "")) < 3 {
		writeErr(w, http.StatusBadRequest, errors.New("that name is too short to search for"))
		return
	}
	if err := s.st.AddAliasFrom(sh.ID, n, "manual"); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// handleRemoveName removes a stored name. A cleaned half of a combined name
// cannot be removed on its own; the stored name it came from is removed.
func (s *Server) handleRemoveName(w http.ResponseWriter, r *http.Request) {
	sh, err := s.showFromPath(r)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	stored, err := s.st.AliasesOf(sh.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	removed := 0
	for _, a := range stored {
		for _, n := range names.Clean(a.Name) {
			if n == req.Name {
				if err := s.st.RemoveAlias(sh.ID, a.Name); err != nil {
					writeErr(w, http.StatusInternalServerError, err)
					return
				}
				removed++
				break
			}
		}
	}
	if removed == 0 {
		writeErr(w, http.StatusNotFound, errors.New("no stored name like that"))
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
