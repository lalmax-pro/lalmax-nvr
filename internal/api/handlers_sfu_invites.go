package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/sfuinvite"
	"github.com/skip2/go-qrcode"
)

type SFUGuestTicketIssuer interface {
	IssueForGuest(context.Context, sfuinvite.Grant) (string, error)
}

func (h *Handler) SetSFUInvitations(store *sfuinvite.Store, issuer SFUGuestTicketIssuer) {
	h.sfuInvites = store
	h.sfuGuestTickets = issuer
}

func sfuInviteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sfuinvite.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid invitation request")
	case errors.Is(err, sfuinvite.ErrDenied):
		writeError(w, http.StatusForbidden, "operation denied")
	case errors.Is(err, sfuinvite.ErrGone):
		writeError(w, http.StatusGone, "invitation or meeting unavailable")
	case errors.Is(err, sfuinvite.ErrLimit):
		writeError(w, http.StatusTooManyRequests, "invitation limit reached")
	case errors.Is(err, sfuinvite.ErrLocked):
		writeError(w, http.StatusLocked, "meeting locked")
	case errors.Is(err, sfuinvite.ErrConflict):
		writeError(w, http.StatusConflict, "meeting state changed")
	default:
		writeError(w, http.StatusServiceUnavailable, "SFU invitations unavailable")
	}
}

func (h *Handler) sfuInviteRequest(w http.ResponseWriter, r *http.Request, input any) bool {
	w.Header().Set("Cache-Control", "no-store")
	if h.sfuInvites == nil {
		writeError(w, http.StatusServiceUnavailable, "SFU invitations unavailable")
		return false
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "unexpected query parameters")
		return false
	}
	return sfuDecodeJSON(w, r, input)
}

func (h *Handler) sfuHostRequest(w http.ResponseWriter, r *http.Request, input any) (string, bool) {
	if !h.sfuInviteRequest(w, r, input) {
		return "", false
	}
	principal, ok := sfuPrincipal(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
	}
	return principal, ok
}

func (h *Handler) sfuGuestRequest(w http.ResponseWriter, r *http.Request, input any) *model.User {
	if !h.sfuInviteRequest(w, r, input) {
		return nil
	}
	user := middleware.ContextUser(r)
	if user == nil || !user.Enabled || user.ID <= 0 {
		sfuInviteError(w, sfuinvite.ErrDenied)
		return nil
	}
	return user
}

func sfuDisplayName(user *model.User) string {
	if name := strings.TrimSpace(user.DisplayName); name != "" && name != user.Username {
		return name + "（" + user.Username + "）"
	}
	return user.Username
}

func (h *Handler) issueSFUInvite(w http.ResponseWriter, r *http.Request) {
	var input struct {
		sfuinvite.Key
		Minutes int `json:"minutes"`
	}
	owner, ok := h.sfuHostRequest(w, r, &input)
	if !ok {
		return
	}
	invite, err := h.sfuInvites.Issue(input.Key, owner, sfuDisplayName(middleware.ContextUser(r)), input.Minutes)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, invite)
}

func (h *Handler) listSFUApplications(w http.ResponseWriter, r *http.Request) {
	var key sfuinvite.Key
	owner, ok := h.sfuHostRequest(w, r, &key)
	if !ok {
		return
	}
	queue, err := h.sfuInvites.Queue(key, owner)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, queue)
}

func (h *Handler) revokeSFUInvite(w http.ResponseWriter, r *http.Request) {
	var key sfuinvite.Key
	owner, ok := h.sfuHostRequest(w, r, &key)
	if !ok {
		return
	}
	if err := h.sfuInvites.Revoke(key, owner); err != nil {
		sfuInviteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) decideSFUApplication(w http.ResponseWriter, r *http.Request) {
	var input struct {
		sfuinvite.Key
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}
	owner, ok := h.sfuHostRequest(w, r, &input)
	if !ok {
		return
	}
	if err := h.sfuInvites.Decide(input.Key, owner, input.ID, input.Decision); err != nil {
		sfuInviteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) moderateSFUParticipant(w http.ResponseWriter, r *http.Request) {
	var input struct {
		sfuinvite.Key
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	owner, ok := h.sfuHostRequest(w, r, &input)
	if !ok {
		return
	}
	if err := h.sfuInvites.Moderate(input.Key, owner, input.ID, input.Action); err != nil {
		sfuInviteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validSFUInviteOrigin(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	if origin != u.Scheme+"://"+u.Host || (r.TLS != nil && u.Scheme != "https") {
		return false
	}
	return r.Header.Get("Origin") == "" || r.Header.Get("Origin") == origin
}

func (h *Handler) renderSFUInviteQR(w http.ResponseWriter, r *http.Request) {
	var input struct {
		sfuinvite.Key
		Token  string `json:"token"`
		Origin string `json:"origin"`
	}
	owner, ok := h.sfuHostRequest(w, r, &input)
	if !ok {
		return
	}
	if !validSFUInviteOrigin(r, input.Origin) {
		sfuInviteError(w, sfuinvite.ErrInvalid)
		return
	}
	if _, host := h.sfuInvites.Describe(input.Key, owner); !host {
		sfuInviteError(w, sfuinvite.ErrDenied)
		return
	}
	room, err := h.sfuInvites.Preview(input.Token)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	if room.Key != input.Key {
		sfuInviteError(w, sfuinvite.ErrDenied)
		return
	}
	png, err := qrcode.Encode(input.Origin+"/sfu-meet/#invite="+input.Token, qrcode.Medium, 320)
	if err != nil {
		sfuInviteError(w, sfuinvite.ErrInvalid)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(png)
}

func (h *Handler) previewSFUInvite(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token string `json:"token"`
	}
	if h.sfuGuestRequest(w, r, &input) == nil {
		return
	}
	room, err := h.sfuInvites.Preview(input.Token)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, room)
}

func (h *Handler) applySFUInvite(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token  string `json:"token"`
		Client string `json:"client"`
	}
	user := h.sfuGuestRequest(w, r, &input)
	if user == nil {
		return
	}
	application, err := h.sfuInvites.Apply(input.Token, user.ID, sfuDisplayName(user), input.Client)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, application)
}

type sfuApplicationRequest struct {
	ID     string `json:"id"`
	Client string `json:"client"`
}

func (h *Handler) raiseSFUHand(w http.ResponseWriter, r *http.Request) {
	var input struct {
		sfuApplicationRequest
		Raised bool `json:"raised"`
	}
	user := h.sfuGuestRequest(w, r, &input)
	if user == nil {
		return
	}
	if err := h.sfuInvites.RaiseHand(input.ID, user.ID, input.Client, input.Raised); err != nil {
		sfuInviteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) getSFUApplication(w http.ResponseWriter, r *http.Request) {
	var input sfuApplicationRequest
	user := h.sfuGuestRequest(w, r, &input)
	if user == nil {
		return
	}
	application, err := h.sfuInvites.Status(input.ID, user.ID, input.Client)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, application)
}

func (h *Handler) cancelSFUApplication(w http.ResponseWriter, r *http.Request) {
	var input sfuApplicationRequest
	user := h.sfuGuestRequest(w, r, &input)
	if user == nil {
		return
	}
	if err := h.sfuInvites.Cancel(input.ID, user.ID, input.Client); err != nil {
		sfuInviteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) createSFUGuestTicket(w http.ResponseWriter, r *http.Request) {
	var input sfuApplicationRequest
	user := h.sfuGuestRequest(w, r, &input)
	if user == nil {
		return
	}
	grant, err := h.sfuInvites.Admit(input.ID, user.ID, input.Client)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	if h.sfuGuestTickets == nil {
		writeError(w, http.StatusServiceUnavailable, "SFU signaling unavailable")
		return
	}
	ticket, err := h.sfuGuestTickets.IssueForGuest(r.Context(), grant)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	h.writeSFUTicket(w, ticket)
}

func (h *Handler) assistSFUMeeting(w http.ResponseWriter, r *http.Request) {
	var input struct {
		sfuApplicationRequest
		Operation string `json:"operation"`
		Target    string `json:"target"`
		Action    string `json:"action"`
	}
	user := h.sfuGuestRequest(w, r, &input)
	if user == nil {
		return
	}
	q, err := h.sfuInvites.Assist(input.ID, user.ID, input.Client, input.Operation, input.Target, input.Action)
	if err != nil {
		sfuInviteError(w, err)
		return
	}
	if input.Operation == "queue" {
		writeJSON(w, 200, q)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
