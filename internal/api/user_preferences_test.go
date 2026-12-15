package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/lalmax-pro/lalmax-nvr/internal/middleware"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/stretchr/testify/require"
)

func TestDashboardPreferenceKeepsHiddenSlots(t *testing.T) {
	db, _ := setupTestDB(t)
	h := &Handler{db: db}
	router := chi.NewRouter()
	router.Put("/preferences/{namespace}", h.userPreference)
	router.Get("/preferences/{namespace}", h.userPreference)

	request := func(method, value string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/preferences/dashboard", strings.NewReader(value))
		r = r.WithContext(context.WithValue(r.Context(), middleware.UserContextKey, &model.User{Username: "admin"}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	const saved = `{"layout":1,"slots":["a","b","c","d"],"fit":"cover"}`
	require.Equal(t, http.StatusOK, request(http.MethodPut, saved).Code)
	require.JSONEq(t, saved, request(http.MethodGet, "").Body.String())
	require.Equal(t, http.StatusBadRequest, request(http.MethodPut, `{"layout":4,"slots":["a"]}`).Code)
	require.Equal(t, http.StatusBadRequest, request(http.MethodPut, `{"layout":1,"slots":[null`+strings.Repeat(",null", 16)+`]}`).Code)
}
