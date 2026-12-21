package savings

import (
	"context"
	"errors"
)

var ErrDuplicate = errors.New("duplicate savings date")
var ErrNotFound = errors.New("savings record not found")

type Record struct {
	ID         string `json:"id"`
	RecordedOn string `json:"recorded_on"`
	Amount     int64  `json:"amount"`
	Memo       string `json:"memo"`
}

type Store interface {
	List(ctx context.Context, user string) ([]Record, error)
	Save(ctx context.Context, user string, record Record) error
	Delete(ctx context.Context, user, id string) error
}
