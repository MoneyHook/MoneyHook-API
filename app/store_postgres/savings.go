package store_postgres

import (
	"MoneyHook/MoneyHook-API/savings"
	"context"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type SavingsStore struct{ db *gorm.DB }

func NewSavingsStore(db *gorm.DB) *SavingsStore {
	// GORM includes balances and private notes in SQL logs on failed writes.
	return &SavingsStore{db: db.Session(&gorm.Session{Logger: logger.Discard})}
}

func (s *SavingsStore) List(ctx context.Context, user string) ([]savings.Record, error) {
	records := []savings.Record{}
	err := s.db.WithContext(ctx).Table("savings_records").
		Select("CAST(id AS TEXT) AS id, TO_CHAR(recorded_on, 'YYYY-MM-DD') AS recorded_on, amount, memo").
		Where("user_no = ?", user).Order("recorded_on DESC").Scan(&records).Error
	return records, err
}

func (s *SavingsStore) Save(ctx context.Context, user string, r savings.Record) error {
	db := s.db.WithContext(ctx)
	var result *gorm.DB
	if r.ID == "" {
		result = db.Exec("INSERT INTO savings_records (user_no, recorded_on, amount, memo) VALUES (?, ?, ?, ?)", user, r.RecordedOn, r.Amount, r.Memo)
	} else {
		result = db.Exec("UPDATE savings_records SET recorded_on = ?, amount = ?, memo = ?, updated_at = CURRENT_TIMESTAMP WHERE user_no = ? AND id = ?", r.RecordedOn, r.Amount, r.Memo, user, r.ID)
	}
	var pgErr *pgconn.PgError
	if errors.As(result.Error, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_savings_user_date" {
		return savings.ErrDuplicate
	}
	return savingsWriteResult(result)
}

func (s *SavingsStore) Delete(ctx context.Context, user, id string) error {
	return savingsWriteResult(s.db.WithContext(ctx).Exec("DELETE FROM savings_records WHERE user_no = ? AND id = ?", user, id))
}

func savingsWriteResult(result *gorm.DB) error {
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return savings.ErrNotFound
	}
	return nil
}
