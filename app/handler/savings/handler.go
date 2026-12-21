package savings

import (
	"MoneyHook/MoneyHook-API/handler/internal/httpx"
	"MoneyHook/MoneyHook-API/savings"
	"errors"
	"github.com/labstack/echo/v4"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"
)

type Handler struct{ store savings.Store }

func New(store savings.Store) *Handler { return &Handler{store: store} }

func (h *Handler) List(c echo.Context) error {
	user, err := httpx.UserID(c)
	if err != nil {
		return httpx.RespondV1Unauthorized(c)
	}
	records, err := h.store.List(c.Request().Context(), user)
	if err != nil {
		return httpx.RespondV1Error(c, 500, "INTERNAL_ERROR", "貯金メモの取得に失敗しました", nil)
	}
	return c.JSON(http.StatusOK, records)
}

type request struct {
	RecordedOn string `json:"recorded_on"`
	Amount     *int64 `json:"amount"`
	Memo       string `json:"memo"`
}

func (h *Handler) Write(c echo.Context) error {
	user, err := httpx.UserID(c)
	if err != nil {
		return httpx.RespondV1Unauthorized(c)
	}
	id := c.Param("id")
	if c.Request().Method != http.MethodPost {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n < 1 || strconv.FormatInt(n, 10) != id {
			return httpx.RespondV1Error(c, 400, "INVALID_ID", "記録IDが不正です", nil)
		}
	}
	ctx := c.Request().Context()
	if c.Request().Method == http.MethodDelete {
		return respond(c, h.store.Delete(ctx, user, id))
	}
	var input request
	if err := httpx.DecodeV1JSON(c, &input); err != nil {
		return httpx.RespondV1Error(c, 400, "INVALID_JSON", "JSON形式が不正です", nil)
	}
	fields := map[string]string{}
	if date, err := time.Parse(time.DateOnly, input.RecordedOn); err != nil || date.Year() < 1 {
		fields["recorded_on"] = "実在する日付を指定してください"
	}
	if input.Amount == nil || *input.Amount < 0 || *input.Amount > 9007199254740991 {
		fields["amount"] = "0〜9,007,199,254,740,991円の整数を指定してください"
	}
	if utf8.RuneCountInString(input.Memo) > 500 {
		fields["memo"] = "500文字以内で入力してください"
	}
	if len(fields) > 0 {
		return httpx.RespondV1Error(c, 422, "VALIDATION_ERROR", "入力内容を確認してください", fields)
	}
	return respond(c, h.store.Save(ctx, user, savings.Record{ID: id, RecordedOn: input.RecordedOn, Amount: *input.Amount, Memo: input.Memo}))
}

func respond(c echo.Context, err error) error {
	switch {
	case errors.Is(err, savings.ErrNotFound):
		return httpx.RespondV1Error(c, 404, "NOT_FOUND", "記録が見つかりません", nil)
	case errors.Is(err, savings.ErrDuplicate):
		return httpx.RespondV1Error(c, 409, "SAVINGS_DATE_CONFLICT", "この日付は登録済みです", nil)
	case err != nil:
		return httpx.RespondV1Error(c, 500, "INTERNAL_ERROR", "貯金メモの変更に失敗しました", nil)
	default:
		return c.NoContent(http.StatusNoContent)
	}
}
