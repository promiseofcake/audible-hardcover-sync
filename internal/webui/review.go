package webui

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/kbuechl/audible-hardcover-sync/internal/app"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// maxDecisionASINs caps one decision request; maxASINLen bounds an ASIN.
const (
	maxDecisionASINs = 1000
	maxASINLen       = 32
)

var errInvalidASIN = errors.New("invalid ASIN")

// validASIN reports whether s looks like an ASIN: 1 to maxASINLen letters
// and digits.
func validASIN(s string) bool {
	if s == "" || len(s) > maxASINLen {
		return false
	}
	for _, c := range s {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

type reviewBookDTO struct {
	ASIN            string  `json:"asin"`
	Title           string  `json:"title"`
	Author          string  `json:"author"`
	CoverURL        string  `json:"coverUrl,omitempty"`
	Shared          bool    `json:"shared"`
	Status          string  `json:"status"`
	PercentComplete float64 `json:"percentComplete"`
	Decision        string  `json:"decision"`
	CanRemove       bool    `json:"canRemove"`
}

func (s *Server) handleReviewList(w http.ResponseWriter, r *http.Request) {
	filter := r.URL.Query().Get("filter")
	switch filter {
	case app.ReviewWaiting, app.ReviewSynced, app.ReviewNotWanted:
	default:
		writeError(w, http.StatusBadRequest, errors.New("filter must be waiting, synced or not_wanted"))
		return
	}
	items, err := s.svc.ReviewBooks(filter, r.URL.Query().Get("q"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	dtos := make([]reviewBookDTO, 0, len(items))
	for _, it := range items {
		dtos = append(dtos, reviewBookDTO{
			ASIN: it.ASIN, Title: it.Title, Author: it.Author, CoverURL: it.CoverURL,
			Shared: it.Shared, Status: string(it.Status), PercentComplete: it.PercentComplete,
			Decision: string(it.Decision), CanRemove: it.CanRemove,
		})
	}
	writeJSON(w, http.StatusOK, dtos)
}

func (s *Server) handleReviewDecision(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ASINs    []string `json:"asins"`
		Decision string   `json:"decision"`
	}
	if !decode(w, r, &req) {
		return
	}
	d := state.Decision(req.Decision)
	switch d {
	case state.DecisionSync, state.DecisionNotWanted, state.DecisionNone:
	default:
		writeError(w, http.StatusBadRequest, errors.New(`decision must be "sync", "not_wanted" or ""`))
		return
	}
	if len(req.ASINs) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("choose at least one book"))
		return
	}
	if len(req.ASINs) > maxDecisionASINs {
		writeError(w, http.StatusBadRequest, fmt.Errorf("choose at most %d books", maxDecisionASINs))
		return
	}
	for _, asin := range req.ASINs {
		if !validASIN(asin) {
			writeError(w, http.StatusBadRequest, errInvalidASIN)
			return
		}
	}
	for _, asin := range req.ASINs {
		release, busy := s.claimBook(asin, "decision")
		if busy != "" {
			writeError(w, http.StatusConflict, busyError(busy))
			return
		}
		defer release()
	}
	err := s.svc.SetReviewDecision(req.ASINs, d)
	if errors.Is(err, state.ErrUnknownASIN) {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if d == state.DecisionNotWanted {
		// A Not wanted book's waiting import is dropped.
		for _, asin := range req.ASINs {
			if _, err := s.store.CancelQueuedImport(asin); err != nil {
				slog.Error("cancel queued import", "asin", asin, "error", err)
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

type removePreviewDTO struct {
	Deletes     []string `json:"deletes"`
	AlsoDeletes []string `json:"alsoDeletes"`
	// Token names this plan; Remove needs it back to act.
	Token string `json:"token"`
}

// removeStatus maps a Remove error to an HTTP status.
func removeStatus(err error) int {
	switch {
	case errors.Is(err, app.ErrNothingToRemove), errors.Is(err, state.ErrUnknownASIN):
		return http.StatusNotFound
	case errors.Is(err, app.ErrRemovePlanChanged), errors.Is(err, app.ErrNotSyncing):
		return http.StatusConflict
	case errors.Is(err, app.ErrSyncRunning):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func (s *Server) handleRemovePreview(w http.ResponseWriter, r *http.Request) {
	asin := r.PathValue("asin")
	if !validASIN(asin) {
		writeError(w, http.StatusBadRequest, errInvalidASIN)
		return
	}
	p, err := s.svc.PreviewRemove(r.Context(), asin)
	if err != nil {
		writeError(w, removeStatus(err), err)
		return
	}
	dto := removePreviewDTO{Deletes: p.Deletes, AlsoDeletes: p.AlsoDeletes, Token: p.Token}
	if dto.Deletes == nil {
		dto.Deletes = []string{}
	}
	if dto.AlsoDeletes == nil {
		dto.AlsoDeletes = []string{}
	}
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleRemove(w http.ResponseWriter, r *http.Request) {
	asin := r.PathValue("asin")
	if !validASIN(asin) {
		writeError(w, http.StatusBadRequest, errInvalidASIN)
		return
	}
	// The confirm carries the token of the plan the dialog showed.
	var req struct {
		Token string `json:"token"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &req) {
			return
		}
	}
	if err := s.svc.Remove(r.Context(), asin, req.Token); err != nil {
		slog.Warn("remove from hardcover failed", "asin", asin, "reason", err.Error())
		writeError(w, removeStatus(err), err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
