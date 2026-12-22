package savings

import (
	"MoneyHook/MoneyHook-API/router"
	"MoneyHook/MoneyHook-API/savings"
	"context"
	"github.com/labstack/echo/v4"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubStore struct {
	savings.Store
	user   string
	record savings.Record
	err    error
}

func (s *stubStore) Save(_ context.Context, user string, r savings.Record) error {
	s.user = user
	s.record = r
	return s.err
}

func TestWrite(t *testing.T) {
	const valid = `{"recorded_on":"2026-03-01","amount":0}`
	for _, tc := range []struct {
		name, body, user string
		err              error
		status           int
	}{
		{"unauthenticated", valid, "", nil, 401},
		{"invalid date", `{"recorded_on":"2026-02-29","amount":10}`, "42", nil, 422},
		{"missing amount", `{"recorded_on":"2026-01-01"}`, "42", nil, 422},
		{"negative", `{"recorded_on":"2026-01-01","amount":-1}`, "42", nil, 422},
		{"long memo", `{"recorded_on":"2026-01-01","amount":1,"memo":"` + strings.Repeat("あ", 501) + `"}`, "42", nil, 422},
		{"duplicate", valid, "42", savings.ErrDuplicate, 409},
		{"other user", valid, "42", savings.ErrNotFound, 404},
		{"zero", valid, "42", nil, 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("PUT", "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			c := echo.New().NewContext(req, res)
			c.SetParamNames("id")
			c.SetParamValues("123")
			if tc.user != "" {
				c.Set(router.ContextKeyUserNo, tc.user)
			}
			store := &stubStore{err: tc.err}
			if err := New(store).Write(c); err != nil || res.Code != tc.status {
				t.Fatalf("status=%d err=%v body=%s", res.Code, err, res.Body)
			}
			if tc.status == 204 && (store.user != "42" || store.record.ID != "123" || store.record.Amount != 0) {
				t.Fatalf("unexpected write: %+v", store)
			}
		})
	}
}
