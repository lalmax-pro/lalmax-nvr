package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfubridge"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lalmax/sfu"
)

type SFURoomManager interface {
	ListRooms(context.Context, string) ([]sfu.Snapshot, error)
	CreateRoom(context.Context, string, string) (sfu.Snapshot, error)
	CloseRoom(context.Context, string, string, string) error
}

func (h *Handler) SetSFURoomManager(rooms SFURoomManager) { h.sfuRooms = rooms }

type sfuRoomResponse struct {
	ID           string `json:"id"`
	Generation   string `json:"generation"`
	Participants int    `json:"participants"`
	Title        string `json:"title"`
	Host         bool   `json:"host"`
}

func (h *Handler) sfuRoomStatus(s sfu.Snapshot, principal string) sfuRoomResponse {
	participants := 0
	for _, p := range s.Participants {
		if !strings.HasPrefix(p.ID, "bridge_") {
			participants++
		}
	}
	out := sfuRoomResponse{ID: s.Key.ID, Generation: s.Generation, Participants: participants}
	if h.sfuInvites != nil {
		out.Title, out.Host = h.sfuInvites.Describe(sfuinvite.Key{RoomID: s.Key.ID, Generation: s.Generation}, principal)
	}
	if out.Title == "" {
		out.Title = out.ID
	}
	return out
}
func (h *Handler) sfuRoomRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	principal, ok := sfuPrincipal(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return "", false
	}
	if h.sfuRooms == nil {
		writeError(w, http.StatusServiceUnavailable, "SFU rooms unavailable")
		return "", false
	}
	return principal, true
}
func (h *Handler) listMeetHistory(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.sfuRoomRequest(w, r)
	if !ok {
		return
	}
	reader, ok := h.sfuRooms.(interface {
		MeetHistoryPage(context.Context, string, int) ([]storage.MeetHistory, error)
	})
	if !ok {
		writeError(w, 503, "meeting history unavailable")
		return
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		value, err := strconv.ParseUint(raw, 10, 31)
		if err != nil {
			writeError(w, 400, "invalid offset")
			return
		}
		offset = int(value)
	}
	history, err := reader.MeetHistoryPage(r.Context(), principal, offset)
	if err != nil {
		sfuRoomError(w, err)
		return
	}
	writeJSON(w, 200, history)
}

func (h *Handler) deleteMeetHistory(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.sfuRoomRequest(w, r)
	if !ok {
		return
	}
	writer, ok := h.sfuRooms.(interface {
		DeleteMeetHistory(context.Context, string, string) error
	})
	if !ok {
		writeError(w, 503, "meeting history unavailable")
		return
	}
	id := chi.URLParam(r, "id")
	if id == "" || len(id) > 64 {
		writeError(w, 400, "invalid history id")
		return
	}
	if err := writer.DeleteMeetHistory(r.Context(), principal, id); err != nil {
		sfuRoomError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func sfuRoomError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sfubridge.ErrDenied):
		writeError(w, http.StatusForbidden, "operation denied")
	case errors.Is(err, sfu.ErrInvalidID):
		writeError(w, http.StatusBadRequest, "invalid room request")
	case errors.Is(err, sfu.ErrRoomExists):
		writeError(w, http.StatusConflict, "room already exists")
	case errors.Is(err, sfu.ErrRoomNotFound):
		writeError(w, http.StatusNotFound, "room not found")
	case errors.Is(err, sfubridge.ErrLimit):
		writeError(w, http.StatusTooManyRequests, "room limit reached")
	case errors.Is(err, sfubridge.ErrClosed):
		writeError(w, http.StatusServiceUnavailable, "SFU rooms unavailable")
	default:
		writeError(w, http.StatusInternalServerError, "room operation failed")
	}
}
func (h *Handler) listSFURooms(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.sfuRoomRequest(w, r)
	if !ok {
		return
	}
	rooms, err := h.sfuRooms.ListRooms(r.Context(), principal)
	if err != nil {
		sfuRoomError(w, err)
		return
	}
	out := make([]sfuRoomResponse, 0, len(rooms))
	for _, room := range rooms {
		out = append(out, h.sfuRoomStatus(room, principal))
	}
	writeJSON(w, http.StatusOK, out)
}
func (h *Handler) createSFURoom(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.sfuRoomRequest(w, r)
	if !ok {
		return
	}
	var input struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if !sfuDecodeJSON(w, r, &input) {
		return
	}
	input.Title = strings.TrimSpace(input.Title)
	if utf8.RuneCountInString(input.Title) > 64 || strings.IndexFunc(input.Title, unicode.IsControl) >= 0 {
		writeError(w, http.StatusBadRequest, "invalid meeting title")
		return
	}
	if input.Title != "" {
		if h.sfuInvites == nil {
			writeError(w, http.StatusServiceUnavailable, "SFU invitations unavailable")
			return
		}
		if input.ID == "" {
			input.ID = rand.Text()
		}
	}
	room, err := h.sfuRooms.CreateRoom(r.Context(), principal, input.ID)
	if err != nil {
		sfuRoomError(w, err)
		return
	}
	if input.Title != "" {
		key := sfuinvite.Key{RoomID: room.Key.ID, Generation: room.Generation}
		if err := h.sfuInvites.SetTitle(key, principal, input.Title); err != nil {
			sfuInviteError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, h.sfuRoomStatus(room, principal))
}
func (h *Handler) closeSFURoom(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.sfuRoomRequest(w, r)
	if !ok {
		return
	}
	if err := h.sfuRooms.CloseRoom(r.Context(), principal, chi.URLParam(r, "id"), r.URL.Query().Get("generation")); err != nil {
		sfuRoomError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Aggregate only after ListRooms has authorized the operator. Never return
// publication IDs, room names, participant identities or playback credentials.
func (h *Handler) sfuDiagnostics(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.sfuRoomRequest(w, r)
	if !ok {
		return
	}
	rooms, err := h.sfuRooms.ListRooms(r.Context(), principal)
	if err != nil {
		sfuRoomError(w, err)
		return
	}
	var stats struct {
		Ready         bool `json:"media_ready"`
		Rooms         int  `json:"rooms"`
		Participants  int  `json:"participants"`
		Bridges       int  `json:"bridges"`
		Recordings    int  `json:"recordings"`
		Publications  int  `json:"publications"`
		Subscriptions int  `json:"subscriptions"`
		Limit         int  `json:"subscription_limit"`
	}
	if engine, ok := h.sfuRooms.(interface{ MediaReady() bool }); ok {
		stats.Ready = engine.MediaReady()
	}
	for _, room := range rooms {
		if room.Closed {
			continue
		}
		stats.Rooms++
		stats.Publications += len(room.Publications)
		stats.Subscriptions += len(room.Subscriptions)
		stats.Limit += room.SubscriptionLimit
		if room.Recording != nil {
			stats.Recordings++
		}
		for _, p := range room.Participants {
			if strings.HasPrefix(p.ID, "bridge_") {
				stats.Bridges++
			} else {
				stats.Participants++
			}
		}
	}
	writeJSON(w, 200, stats)
}
