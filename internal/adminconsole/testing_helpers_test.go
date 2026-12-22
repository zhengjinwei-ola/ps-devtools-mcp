package adminconsole

import (
	"context"
	"net/http/httptest"
	"strings"
)

func httptestRequest(h *Handler, method, path, body, actor, role string, withCSRF bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
	r.Header.Set(actorHeader, actor)
	r.Header.Set(roleHeader, role)
	if withCSRF {
		r.Header.Set("Origin", "https://admin.example.invalid")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(csrfHeader, h.csrfToken(identity{Actor: actor, Role: role}))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
