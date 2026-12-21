//go:build integration

package migration

import (
	h "MoneyHook/MoneyHook-API/household"
	"MoneyHook/MoneyHook-API/model"
	"MoneyHook/MoneyHook-API/savings"
	userdomain "MoneyHook/MoneyHook-API/user"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"MoneyHook/MoneyHook-API/store_postgres"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestIntegrationPostgreSQL(t *testing.T) {
	rawDSN := os.Getenv("MIGRATION_TEST_POSTGRES_DSN")
	if rawDSN == "" {
		t.Skip("MIGRATION_TEST_POSTGRES_DSN is not set")
	}

	admin, err := gorm.Open(postgres.Open(rawDSN), &gorm.Config{})
	if err != nil {
		t.Fatalf("connect to PostgreSQL test server: %v", err)
	}
	schemaName := fmt.Sprintf("moneyhooks_migration_test_%d", time.Now().UnixNano())
	mustExec(t, admin, fmt.Sprintf("CREATE SCHEMA %s", quoteIdentifier(schemaName)))
	t.Cleanup(func() {
		admin.Exec(fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", quoteIdentifier(schemaName)))
		closeGormDB(admin)
	})

	parsed, err := url.Parse(rawDSN)
	if err != nil {
		t.Fatalf("parse PostgreSQL DSN: %v", err)
	}
	query := parsed.Query()
	query.Set("search_path", schemaName)
	parsed.RawQuery = query.Encode()
	testDB, err := gorm.Open(postgres.New(postgres.Config{DSN: parsed.String(), PreferSimpleProtocol: true}), &gorm.Config{
		DisableForeignKeyConstraintWhenMigrating: true,
		IgnoreRelationshipsWhenMigrating:         true,
	})
	if err != nil {
		t.Fatalf("connect to PostgreSQL test schema: %v", err)
	}
	t.Cleanup(func() { closeGormDB(testDB) })

	exerciseMigration(t, testDB, schemaName)
}

func exerciseMigration(t *testing.T, db *gorm.DB, databaseName string) {
	t.Helper()
	ctx := context.Background()
	createLegacyAuthSchema(t, db)
	err := Run(ctx, db, databaseName, Options{})
	if err == nil || !strings.Contains(err.Error(), "duplicated") {
		t.Fatalf("duplicate legacy identity migration error = %v", err)
	}
	if db.Migrator().HasTable("user_token") || db.Migrator().HasColumn("users", "email") || db.Migrator().HasColumn("users", "password") {
		t.Fatal("legacy authentication storage was not removed")
	}
	mustExec(t, db, "DELETE FROM users WHERE user_no = ?", 98)
	createLegacyBudgetSchema(t, db)
	if err := Run(ctx, db, databaseName, Options{}); err != nil {
		t.Fatalf("migrate empty database: %v", err)
	}
	for _, column := range []string{"accent_color", "theme_mode", "chart_palette", "default_transaction_scope"} {
		if !db.Migrator().HasColumn("users", column) {
			t.Fatalf("users.%s was not added by migration", column)
		}
	}
	t.Run("savings", func(t *testing.T) { exerciseSavings(t, db) })
	if !db.Migrator().HasTable("budget") {
		t.Fatal("budget table was not added by migration")
	}
	if !db.Migrator().HasColumn("budget", "effective_from") {
		t.Fatal("budget.effective_from was not added by migration")
	}
	budgetKeys, err := loadForeignKeys(ctx, db, "budget")
	if err != nil || !containsForeignKey(budgetKeys, foreignKeyRequirement{Column: "user_no", ReferencedTable: "users", ReferencedColumn: "user_no"}) {
		t.Fatalf("budget foreign key was not added: keys=%v error=%v", budgetKeys, err)
	}
	primaryKeyColumns, err := loadPrimaryKeyColumns(ctx, db, "budget")
	if err != nil || !sameStringSlice(primaryKeyColumns, budgetPrimaryKeyColumns) {
		t.Fatalf("budget primary key columns = %v, want %v (error=%v)", primaryKeyColumns, budgetPrimaryKeyColumns, err)
	}
	exerciseBudgetAndSettingsStores(t, db)
	var preservedLegacyUser int64
	if err := db.Table("users").Where("user_no = ? AND user_id = ?", 99, "duplicate-legacy-id").Count(&preservedLegacyUser).Error; err != nil || preservedLegacyUser != 1 {
		t.Fatalf("legacy user identity was not preserved: count=%d error=%v", preservedLegacyUser, err)
	}
	exerciseFirebaseIdentityResolution(t, db)
	assertCount(t, db, "category", 29)
	assertCount(t, db, "sub_category", 91)
	assertCount(t, db, "payment_type", 3)

	mustExec(t, db, "INSERT INTO users (user_id) VALUES (?)", "integration-sequence-user")
	var generatedUserNo uint64
	if err := db.Table("users").Select("user_no").Where("user_id = ?", "integration-sequence-user").Scan(&generatedUserNo).Error; err != nil {
		t.Fatalf("read generated user number: %v", err)
	}
	if generatedUserNo <= systemUserNo {
		t.Fatalf("generated user number = %d, want greater than %d", generatedUserNo, systemUserNo)
	}

	mustExec(t, db, "UPDATE category SET category_name = ?, order_num = ? WHERE category_id = ?", "broken", 999, 1)
	mustExec(t, db, "DELETE FROM sub_category WHERE user_no = ? AND category_id = ? AND sub_category_name = ?", systemUserNo, 29, "なし")
	mustExec(t, db, "INSERT INTO sub_category (user_no, category_id, sub_category_name) VALUES (?, ?, ?)", systemUserNo, 29, "custom")
	mustExec(t, db, fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", quoteIdentifier("monthly_transaction"), quoteIdentifier("include_flg")))
	mustExec(t, db, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s VARCHAR(32)", quoteIdentifier("payment_type"), quoteIdentifier("preserved_extra_column")))
	mustExec(t, db, fmt.Sprintf("CREATE TABLE %s (%s INTEGER)", quoteIdentifier("preserved_extra_table"), quoteIdentifier("id")))
	paymentTypeIndexes, err := loadUniqueIndexes(ctx, db, "payment_type")
	if err != nil {
		t.Fatalf("load payment type indexes: %v", err)
	}
	paymentTypeIndexName := ""
	for _, index := range paymentTypeIndexes {
		if sameStringSet(index.Columns, []string{"payment_type_name"}) {
			paymentTypeIndexName = index.Name
			break
		}
	}
	if paymentTypeIndexName == "" {
		t.Fatal("payment type unique index was not found before drift test")
	}

	mustExec(t, db, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", quoteIdentifier("payment_type"), quoteIdentifier(paymentTypeIndexName)))
	mustExec(t, db, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", quoteIdentifier("monthly_transaction"), quoteIdentifier("fk_monthly_transaction_user")))

	if err := Run(ctx, db, databaseName, Options{}); err != nil {
		t.Fatalf("repair schema drift: %v", err)
	}
	if !db.Migrator().HasColumn("monthly_transaction", "include_flg") {
		t.Error("missing column was not restored")
	}
	if !db.Migrator().HasColumn("payment_type", "preserved_extra_column") {
		t.Error("extra column was removed")
	}
	if !db.Migrator().HasTable("preserved_extra_table") {
		t.Error("extra table was removed")
	}
	assertCount(t, db, "sub_category", 92)

	var category categorySchema
	if err := db.Where("category_id = ?", 1).Take(&category).Error; err != nil {
		t.Fatalf("load repaired category: %v", err)
	}
	if category.CategoryName != "食費" || category.OrderNum != 1 {
		t.Errorf("category was not reconciled: %+v", category)
	}

	indexes, err := loadUniqueIndexes(ctx, db, "payment_type")
	if err != nil || !containsUniqueIndex(indexes, []string{"payment_type_name"}) {
		t.Errorf("unique index was not restored: indexes=%v error=%v", indexes, err)
	}
	keys, err := loadForeignKeys(ctx, db, "monthly_transaction")
	if err != nil || !containsForeignKey(keys, foreignKeyRequirement{Column: "user_no", ReferencedTable: "users", ReferencedColumn: "user_no"}) {
		t.Errorf("foreign key was not restored: keys=%v error=%v", keys, err)
	}

	if err := Run(ctx, db, databaseName, Options{}); err != nil {
		t.Fatalf("repeat idempotent migration: %v", err)
	}
	assertCount(t, db, "sub_category", 92)

	var waitGroup sync.WaitGroup
	errors := make(chan error, 2)
	for range 2 {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			errors <- Run(ctx, db, databaseName, Options{})
		}()
	}
	waitGroup.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Errorf("concurrent migration: %v", err)
		}
	}

	mustExec(t, db, "UPDATE users SET user_id = ? WHERE user_no = ?", "conflicting-system-user", systemUserNo)
	err = Run(ctx, db, databaseName, Options{})
	if err == nil || !strings.Contains(err.Error(), "belongs to user_id") {
		t.Fatalf("system user conflict error = %v", err)
	}
	mustExec(t, db, "UPDATE users SET user_id = ? WHERE user_no = ?", systemUserID, systemUserNo)

	exerciseSampleSeed(t, db, databaseName)
	exerciseLegacySchema(t, db, databaseName)
}

func exerciseBudgetAndSettingsStores(t *testing.T, db *gorm.DB) {
	t.Helper()
	budgetStore := store_postgres.NewBudgetStore(db)
	settingsStore := store_postgres.NewSettingsStore(db)
	legacyBudget, err := budgetStore.GetBudget("99", "2026-07-01")
	if err != nil {
		t.Fatalf("get migrated legacy budget: %v", err)
	}
	if legacyBudget == nil || legacyBudget.MonthlyBudgetAmount != 100000 || legacyBudget.EffectiveFrom != "2026-07-01" {
		t.Fatalf("migrated legacy budget = %+v", legacyBudget)
	}

	settings, err := settingsStore.GetSettings("1")
	if err != nil {
		t.Fatalf("get default user settings: %v", err)
	}
	if settings.AccentColor != "blue" || settings.ThemeMode != "system" || settings.ChartPalette != "default" {
		t.Fatalf("default user settings = %+v", settings)
	}
	accentColor := "rose"
	updatedSettings, err := settingsStore.UpdateSettings("1", &model.UserSettingsUpdate{AccentColor: &accentColor})
	if err != nil {
		t.Fatalf("update user settings: %v", err)
	}
	if updatedSettings.AccentColor != "rose" || updatedSettings.ThemeMode != "system" || updatedSettings.ChartPalette != "default" {
		t.Fatalf("partially updated user settings = %+v", updatedSettings)
	}

	if settings.DefaultTransactionScope != "personal" {
		t.Fatal("default scope is not personal")
	}
	householdScope := "household"
	if _, err := settingsStore.UpdateSettings("1", &model.UserSettingsUpdate{DefaultTransactionScope: &householdScope}); !errors.Is(err, h.Invalid) {
		t.Fatalf("household scope without membership: %v", err)
	}
	familyStore := store_postgres.NewHouseholdStore(db, strings.Repeat("s", 32))
	family, err := familyStore.Create(context.Background(), "1", h.FamilyInput{Name: "設定検証", DisplayName: "本人"}, "settings-create")
	if err != nil {
		t.Fatal(err)
	}
	updatedSettings, err = settingsStore.UpdateSettings("1", &model.UserSettingsUpdate{DefaultTransactionScope: &householdScope})
	if err != nil || updatedSettings.DefaultTransactionScope != "household" || updatedSettings.AccentColor != "rose" {
		t.Fatalf("household setting: %+v %v", updatedSettings, err)
	}
	if err := familyStore.Leave(context.Background(), "1", fmt.Sprint(family.ID), "", family.Version, true); err != nil {
		t.Fatal(err)
	}
	settings, err = settingsStore.GetSettings("1")
	if err != nil || settings.DefaultTransactionScope != "personal" {
		t.Fatalf("archived setting: %+v %v", settings, err)
	}

	unconfiguredBudget, err := budgetStore.GetBudget("1", "2026-07-01")
	if err != nil {
		t.Fatalf("get unconfigured budget: %v", err)
	}
	if unconfiguredBudget != nil {
		t.Fatalf("unconfigured budget = %+v, want nil", unconfiguredBudget)
	}
	firstBudget := &model.Budget{UserNo: "1", MonthlyBudgetAmount: 100000, EffectiveFrom: "2026-07-01"}
	if err := budgetStore.UpsertBudget(firstBudget); err != nil {
		t.Fatalf("create budget: %v", err)
	}
	storedBudget, err := budgetStore.GetBudget("1", "2026-07-01")
	if err != nil {
		t.Fatalf("get created budget: %v", err)
	}
	if *storedBudget != *firstBudget {
		t.Fatalf("created budget = %+v, want %+v", storedBudget, firstBudget)
	}
	secondBudget := &model.Budget{UserNo: "1", MonthlyBudgetAmount: 200000, EffectiveFrom: "2026-08-01"}
	if err := budgetStore.UpsertBudget(secondBudget); err != nil {
		t.Fatalf("add budget history: %v", err)
	}
	storedBudget, err = budgetStore.GetBudget("1", "2026-08-01")
	if err != nil {
		t.Fatalf("get August budget: %v", err)
	}
	if *storedBudget != *secondBudget {
		t.Fatalf("August budget = %+v, want %+v", storedBudget, secondBudget)
	}
	storedBudget, err = budgetStore.GetBudget("1", "2026-07-01")
	if err != nil {
		t.Fatalf("get July budget after August update: %v", err)
	}
	if *storedBudget != *firstBudget {
		t.Fatalf("July budget after August update = %+v, want %+v", storedBudget, firstBudget)
	}
	storedBudget, err = budgetStore.GetBudget("1", "2026-09-01")
	if err != nil {
		t.Fatalf("get September budget: %v", err)
	}
	if *storedBudget != *secondBudget {
		t.Fatalf("September budget = %+v, want %+v", storedBudget, secondBudget)
	}
	updatedAugust := &model.Budget{UserNo: "1", MonthlyBudgetAmount: 250000, EffectiveFrom: "2026-08-01"}
	if err := budgetStore.UpsertBudget(updatedAugust); err != nil {
		t.Fatalf("update August budget: %v", err)
	}
	storedBudget, err = budgetStore.GetBudget("1", "2026-08-01")
	if err != nil {
		t.Fatalf("get updated August budget: %v", err)
	}
	if *storedBudget != *updatedAugust {
		t.Fatalf("updated August budget = %+v, want %+v", storedBudget, updatedAugust)
	}
	storedBudget, err = budgetStore.GetBudget("1", "2026-07-01")
	if err != nil {
		t.Fatalf("get preserved July budget after August overwrite: %v", err)
	}
	if *storedBudget != *firstBudget {
		t.Fatalf("preserved July budget = %+v, want %+v", storedBudget, firstBudget)
	}
}

func exerciseFirebaseIdentityResolution(t *testing.T, db *gorm.DB) {
	t.Helper()
	var store userdomain.Store = store_postgres.NewUserStore(db)

	legacyDigest := sha256.Sum256([]byte("second@example.com"))
	legacyUserID := hex.EncodeToString(legacyDigest[:])
	mustExec(t, db, "UPDATE users SET user_id = ? WHERE user_no = ?", legacyUserID, 99)
	if err := db.Table("transaction").Create(map[string]any{
		"user_no":            99,
		"transaction_name":   "移行前データ",
		"transaction_amount": -100,
		"transaction_date":   "2026-08-29",
		"category_id":        1,
		"sub_category_id":    1,
		"fixed_flg":          false,
	}).Error; err != nil {
		t.Fatalf("create legacy user's business data: %v", err)
	}

	userNo, err := store.ResolveFirebaseUser("firebase-uid-migrated", legacyUserID)
	if err != nil || userNo != "99" {
		t.Fatalf("migrate legacy email hash: userNo=%q error=%v", userNo, err)
	}
	var preservedTransactions int64
	if err := db.Table("transaction").Where("user_no = ?", 99).Count(&preservedTransactions).Error; err != nil || preservedTransactions != 1 {
		t.Fatalf("business data was not preserved: count=%d error=%v", preservedTransactions, err)
	}
	userNo, err = store.ResolveFirebaseUser("firebase-uid-migrated", legacyUserID)
	if err != nil || userNo != "99" {
		t.Fatalf("resolve existing Firebase UID: userNo=%q error=%v", userNo, err)
	}

	newUserNo, err := store.ResolveFirebaseUser("firebase-uid-new", "missing-legacy-id")
	if err != nil || newUserNo == "" {
		t.Fatalf("create Firebase user: userNo=%q error=%v", newUserNo, err)
	}

	mustExec(t, db, "INSERT INTO users (user_id) VALUES (?)", "firebase-uid-conflict")
	mustExec(t, db, "INSERT INTO users (user_id) VALUES (?)", "legacy-id-conflict")
	if _, err := store.ResolveFirebaseUser("firebase-uid-conflict", "legacy-id-conflict"); !errors.Is(err, userdomain.ErrIdentityConflict) {
		t.Fatalf("identity conflict error = %v", err)
	}

	const concurrentRequests = 4
	resolved := make(chan string, concurrentRequests)
	resolutionErrors := make(chan error, concurrentRequests)
	var waitGroup sync.WaitGroup
	for range concurrentRequests {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			resolvedUserNo, resolveErr := store.ResolveFirebaseUser("firebase-uid-concurrent", "missing-concurrent-legacy-id")
			resolved <- resolvedUserNo
			resolutionErrors <- resolveErr
		}()
	}
	waitGroup.Wait()
	close(resolved)
	close(resolutionErrors)
	for resolveErr := range resolutionErrors {
		if resolveErr != nil {
			t.Fatalf("concurrent first access: %v", resolveErr)
		}
	}
	var expectedUserNo string
	for resolvedUserNo := range resolved {
		if resolvedUserNo == "" {
			t.Fatal("concurrent first access returned an empty user number")
		}
		if expectedUserNo == "" {
			expectedUserNo = resolvedUserNo
		}
		if resolvedUserNo != expectedUserNo {
			t.Fatalf("concurrent first access returned multiple users: %q and %q", expectedUserNo, resolvedUserNo)
		}
	}
}

func exerciseSampleSeed(t *testing.T, db *gorm.DB, databaseName string) {
	t.Helper()
	ctx := context.Background()
	var sampleCount int64
	if err := db.Model(&userSchema{}).Where("user_id = ?", sampleUserID).Count(&sampleCount).Error; err != nil {
		t.Fatalf("count disabled sample seed: %v", err)
	}
	if sampleCount != 0 {
		t.Fatalf("sample user exists while seed is disabled")
	}
	options := Options{
		EnableSeedData:    true,
		SeedReferenceTime: time.Date(2026, time.August, 29, 12, 0, 0, 0, time.FixedZone("Asia/Tokyo", 9*60*60)),
	}
	if err := Run(ctx, db, databaseName, options); err != nil {
		t.Fatalf("insert sample seed: %v", err)
	}
	var sampleUser userSchema
	if err := db.Where("user_id = ?", sampleUserID).Take(&sampleUser).Error; err != nil {
		t.Fatalf("load sample user: %v", err)
	}
	assertUserCount(t, db, "payment_resource", sampleUser.UserNo, 3)
	assertUserCount(t, db, "sub_category", sampleUser.UserNo, 7)
	assertUserCount(t, db, "hidden_sub_category", sampleUser.UserNo, 3)
	assertUserCount(t, db, "monthly_transaction", sampleUser.UserNo, 6)
	assertUserCount(t, db, "transaction", sampleUser.UserNo, int64(sampleTransactionCount()))
	assertUserCount(t, db, "budget", sampleUser.UserNo, 6)
	var latestBudget budgetSchema
	if err := db.Where("user_no = ? AND effective_from = ?", sampleUser.UserNo, "2026-08-01").Take(&latestBudget).Error; err != nil {
		t.Fatalf("load latest sample budget: %v", err)
	}
	if latestBudget.MonthlyBudgetAmount != 260000 {
		t.Fatalf("latest sample budget = %d, want 260000", latestBudget.MonthlyBudgetAmount)
	}

	var firstTransaction transactionSchema
	if err := db.Where("user_no = ?", sampleUser.UserNo).Order("transaction_id").Take(&firstTransaction).Error; err != nil {
		t.Fatalf("load first sample transaction: %v", err)
	}
	mustExec(t, db, "UPDATE transaction SET transaction_name = ? WHERE transaction_id = ?", "手動変更", firstTransaction.TransactionID)
	mustExec(t, db, "UPDATE users SET accent_color = ?, theme_mode = ?, chart_palette = ? WHERE user_no = ?", "purple", "dark", "colorful", sampleUser.UserNo)
	if err := Run(ctx, db, databaseName, options); err != nil {
		t.Fatalf("repeat sample seed: %v", err)
	}
	assertUserCount(t, db, "transaction", sampleUser.UserNo, int64(sampleTransactionCount()))
	assertUserCount(t, db, "budget", sampleUser.UserNo, 6)
	var changedCount int64
	if err := db.Table("transaction").Where("user_no = ? AND transaction_name = ?", sampleUser.UserNo, "手動変更").Count(&changedCount).Error; err != nil {
		t.Fatalf("count manually changed sample transactions: %v", err)
	}
	if changedCount != 0 {
		t.Fatalf("sample data was not regenerated: changed transaction count=%d", changedCount)
	}
	var refreshedUser userSchema
	if err := db.Where("user_no = ?", sampleUser.UserNo).Take(&refreshedUser).Error; err != nil {
		t.Fatalf("load refreshed sample user: %v", err)
	}
	if refreshedUser.AccentColor != "blue" || refreshedUser.ThemeMode != "system" || refreshedUser.ChartPalette != "default" {
		t.Fatalf("sample user settings = (%q, %q, %q), want (blue, system, default)", refreshedUser.AccentColor, refreshedUser.ThemeMode, refreshedUser.ChartPalette)
	}
	exerciseSampleSeedWithFamily(t, db, options, sampleUser.UserNo)
}

func exerciseSampleSeedWithFamily(t *testing.T, db *gorm.DB, options Options, userNo uint64) {
	t.Helper()
	var householdID, memberID uint64
	if err := db.Raw("INSERT INTO household (name, state) VALUES ('seed test', 'active') RETURNING household_id").Scan(&householdID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`INSERT INTO household_member (household_id, user_no, role, state, slot_no, display_name)
		VALUES (?, ?, 'admin', 'active', 1, 'sample') RETURNING member_id`, householdID, userNo).Scan(&memberID).Error; err != nil {
		t.Fatal(err)
	}

	otherUser := userSchema{UserID: "seed-family-preserved-user"}
	if err := db.Create(&otherUser).Error; err != nil {
		t.Fatal(err)
	}
	var otherTransaction transactionSchema
	if err := db.Where("user_no = ?", userNo).Order("transaction_id").Take(&otherTransaction).Error; err != nil {
		t.Fatal(err)
	}
	otherTransaction.TransactionID = 0
	otherTransaction.UserNo = otherUser.UserNo
	otherTransaction.PaymentID = nil
	if err := db.Create(&otherTransaction).Error; err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO household_entry (household_id, kind, source_transaction_id, payer_member_id, created_by, updated_by)
		VALUES (?, 'shared', ?, ?, ?, ?), (?, 'proxy', NULL, ?, ?, ?)`,
		householdID, otherTransaction.TransactionID, memberID, memberID, memberID, householdID, memberID, memberID, memberID)
	mustExec(t, db, `INSERT INTO household_entry_data (entry_id, payload)
		SELECT entry_id, '{}'::jsonb FROM household_entry WHERE household_id = ?`, householdID)

	for _, state := range []string{"active", "left", "archived"} {
		t.Run("sample_seed_family_"+state, func(t *testing.T) {
			mustExec(t, db, `UPDATE household_member SET state = ?, slot_no = CASE WHEN ? = 'active' THEN 1 ELSE NULL END
				WHERE member_id = ?`, state, state, memberID)
			var transactions []transactionSchema
			if err := db.Where("user_no = ?", userNo).Order("transaction_id").Limit(2).Find(&transactions).Error; err != nil {
				t.Fatal(err)
			}
			if len(transactions) != 2 {
				t.Fatalf("sample transactions = %d, want at least 2", len(transactions))
			}
			mustExec(t, db, `INSERT INTO household_entry (household_id, kind, source_transaction_id, payer_member_id, created_by, updated_by)
				VALUES (?, 'shared', ?, ?, ?, ?), (?, 'snapshot', ?, ?, ?, ?)`,
				householdID, transactions[0].TransactionID, memberID, memberID, memberID,
				householdID, transactions[1].TransactionID, memberID, memberID, memberID)
			mustExec(t, db, `INSERT INTO household_entry_data (entry_id, payload, corrected_payload, captured_at)
				SELECT entry_id, '{}'::jsonb, '{}'::jsonb, CURRENT_TIMESTAMP FROM household_entry WHERE source_transaction_id IN (?, ?)`,
				transactions[0].TransactionID, transactions[1].TransactionID)
			mustExec(t, db, "UPDATE transaction SET transaction_name = '手動変更' WHERE transaction_id = ?", transactions[0].TransactionID)
			if err := seedSampleData(context.Background(), db, options); err != nil {
				t.Fatalf("refresh sample with family state %s: %v", state, err)
			}
			assertUserCount(t, db, "transaction", userNo, int64(sampleTransactionCount()))
			assertUserCount(t, db, "budget", userNo, 6)
			assertUserCount(t, db, "transaction", otherUser.UserNo, 1)
			assertUserCount(t, db, "household_member", userNo, 1)
			var memberState string
			if err := db.Table("household_member").Select("state").Where("member_id = ?", memberID).Scan(&memberState).Error; err != nil {
				t.Fatal(err)
			}
			if memberState != state {
				t.Fatalf("member state = %q, want %q", memberState, state)
			}
			for _, query := range []string{
				"SELECT COUNT(*) FROM household_entry WHERE household_id = ?",
				"SELECT COUNT(*) FROM household_entry_data d JOIN household_entry e USING (entry_id) WHERE e.household_id = ?",
			} {
				var count int64
				if err := db.Raw(query, householdID).Scan(&count).Error; err != nil {
					t.Fatal(err)
				}
				if count != 2 {
					t.Fatalf("preserved family records = %d, want 2 (other user's shared entry and proxy entry)", count)
				}
			}
			var changedCount int64
			if err := db.Table("transaction").Where("user_no = ? AND transaction_name = '手動変更'", userNo).Count(&changedCount).Error; err != nil {
				t.Fatal(err)
			}
			if changedCount != 0 {
				t.Fatalf("manually changed sample transaction remains after refresh")
			}
		})
	}
}

func createLegacyAuthSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	userNoType := "BIGSERIAL PRIMARY KEY"
	mustExec(t, db, fmt.Sprintf(
		"CREATE TABLE %s (%s VARCHAR(64) NOT NULL, %s %s, %s VARCHAR(128) UNIQUE, %s TEXT)",
		quoteIdentifier("users"),
		quoteIdentifier("user_id"),
		quoteIdentifier("user_no"),
		userNoType,
		quoteIdentifier("email"),
		quoteIdentifier("PASSWORD"),
	))
	mustExec(t, db, fmt.Sprintf(
		"CREATE TABLE %s (%s BIGINT NOT NULL, %s VARCHAR(64) NOT NULL)",
		quoteIdentifier("user_token"),
		quoteIdentifier("user_no"),
		quoteIdentifier("token"),
	))
	insertLegacyUser := fmt.Sprintf(
		"INSERT INTO %s (%s, %s, %s, %s) VALUES (?, ?, ?, ?)",
		quoteIdentifier("users"),
		quoteIdentifier("user_id"),
		quoteIdentifier("user_no"),
		quoteIdentifier("email"),
		quoteIdentifier("PASSWORD"),
	)
	mustExec(t, db, insertLegacyUser, "duplicate-legacy-id", 98, "first@example.com", "password")
	mustExec(t, db, insertLegacyUser, "duplicate-legacy-id", 99, "second@example.com", "password")
	mustExec(t, db, "INSERT INTO user_token (user_no, token) VALUES (?, ?)", 99, "legacy-token")
}

func createLegacyBudgetSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustExec(t, db, `
		CREATE TABLE budget (
			user_no BIGINT NOT NULL PRIMARY KEY,
			monthly_budget_amount BIGINT NOT NULL,
			start_month DATE NOT NULL,
			CONSTRAINT fk_budget_user FOREIGN KEY (user_no) REFERENCES users (user_no)
		)`)
	mustExec(t, db, "INSERT INTO budget (user_no, monthly_budget_amount, start_month) VALUES (?, ?, ?)", 99, 100000, "2026-07-01")
}

func assertUserCount(t *testing.T, db *gorm.DB, table string, userNo uint64, want int64) {
	t.Helper()
	var count int64
	if err := db.Table(table).Where("user_no = ?", userNo).Count(&count).Error; err != nil {
		t.Fatalf("count %s for user %d: %v", table, userNo, err)
	}
	if count != want {
		t.Fatalf("%s count for user %d = %d, want %d", table, userNo, count, want)
	}
}

const legacyFixtureUserID = "legacy-fixture-user"

func insertLegacyCompatibilityFixture(t *testing.T, db *gorm.DB) userSchema {
	t.Helper()
	user := userSchema{UserID: legacyFixtureUserID}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create legacy fixture user: %v", err)
	}
	masterIDs, err := resolveMasterSubCategories(db, []sampleSubCategoryDefinition{
		{CategoryID: 1, Name: "なし"},
		{CategoryID: 5, Name: "スポーツ用品"},
		{CategoryID: 22, Name: "家賃"},
		{CategoryID: 27, Name: "なし"},
	})
	if err != nil {
		t.Fatalf("resolve legacy fixture master sub-categories: %v", err)
	}
	custom := subCategorySchema{UserNo: user.UserNo, CategoryID: 2, SubCategoryName: "旧カスタム"}
	if err := db.Create(&custom).Error; err != nil {
		t.Fatalf("create legacy fixture sub-category: %v", err)
	}
	if err := db.Create(&hiddenSubCategorySchema{UserNo: user.UserNo, SubCategoryID: masterIDs[sampleSubCategoryKey(5, "スポーツ用品")]}).Error; err != nil {
		t.Fatalf("create legacy fixture hidden sub-category: %v", err)
	}
	paymentDate, closingDate := int32(27), int32(31)
	payments := []paymentResourceSchema{
		{PaymentTypeID: 2, UserNo: user.UserNo, PaymentName: "旧カード", PaymentDate: &paymentDate, ClosingDate: &closingDate},
		{PaymentTypeID: 1, UserNo: user.UserNo, PaymentName: "旧現金"},
		{PaymentTypeID: 3, UserNo: user.UserNo, PaymentName: "旧PayPay"},
	}
	paymentIDs := make(map[string]uint64, len(payments))
	for index := range payments {
		if err := db.Create(&payments[index]).Error; err != nil {
			t.Fatalf("create legacy fixture payment %q: %v", payments[index].PaymentName, err)
		}
		paymentIDs[payments[index].PaymentName] = payments[index].PaymentID
	}
	monthlyTransactions := []monthlyTransactionSchema{
		{UserNo: user.UserNo, MonthlyTransactionName: "旧家賃", MonthlyTransactionAmount: -78000, MonthlyTransactionDate: 27, CategoryID: 22, SubCategoryID: masterIDs[sampleSubCategoryKey(22, "家賃")], IncludeFlg: true, PaymentID: paymentIDPointer(paymentIDs, "旧カード")},
		{UserNo: user.UserNo, MonthlyTransactionName: "旧給与", MonthlyTransactionAmount: 200000, MonthlyTransactionDate: 25, CategoryID: 27, SubCategoryID: masterIDs[sampleSubCategoryKey(27, "なし")], IncludeFlg: true, PaymentID: paymentIDPointer(paymentIDs, "旧現金")},
	}
	if err := db.Create(&monthlyTransactions).Error; err != nil {
		t.Fatalf("create legacy fixture monthly transactions: %v", err)
	}
	transactionTime := "12:00:00"
	transactions := []transactionSchema{
		{UserNo: user.UserNo, TransactionName: "旧食費", TransactionAmount: -1500, TransactionDate: "2026-08-03", TransactionTime: &transactionTime, CategoryID: 1, SubCategoryID: masterIDs[sampleSubCategoryKey(1, "なし")], PaymentID: paymentIDPointer(paymentIDs, "旧現金")},
		{UserNo: user.UserNo, TransactionName: "旧外食", TransactionAmount: -2500, TransactionDate: "2026-08-10", CategoryID: 2, SubCategoryID: custom.SubCategoryID, PaymentID: paymentIDPointer(paymentIDs, "旧PayPay")},
		{UserNo: user.UserNo, TransactionName: "旧家賃", TransactionAmount: -78000, TransactionDate: "2026-08-27", CategoryID: 22, SubCategoryID: masterIDs[sampleSubCategoryKey(22, "家賃")], FixedFlg: true, PaymentID: paymentIDPointer(paymentIDs, "旧カード")},
	}
	if err := db.Create(&transactions).Error; err != nil {
		t.Fatalf("create legacy fixture transactions: %v", err)
	}
	return user
}

func exerciseLegacySchema(t *testing.T, db *gorm.DB, databaseName string) {
	t.Helper()
	const legacyPath = "testdata/legacy_postgres.sql"
	legacySQL, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("read legacy schema %s: %v", legacyPath, err)
	}
	if err := db.Exec(string(legacySQL)).Error; err != nil {
		t.Fatalf("apply legacy schema %s: %v", legacyPath, err)
	}
	// PostgreSQL sequences are not advanced by the fixed IDs in the fixture. Run the
	// normal startup repair once before loading the compatibility sample fixture.
	if err := Run(context.Background(), db, databaseName, Options{}); err != nil {
		t.Fatalf("migrate legacy schema before loading compatibility data: %v", err)
	}
	legacyFixtureUser := insertLegacyCompatibilityFixture(t, db)

	mustExec(t, db, "INSERT INTO users (user_id, user_no) VALUES (?, ?)", "legacy-preserved-user", 99)
	options := Options{
		EnableSeedData:    true,
		SeedReferenceTime: time.Date(2026, time.August, 29, 12, 0, 0, 0, time.FixedZone("Asia/Tokyo", 9*60*60)),
	}
	if err := Run(context.Background(), db, databaseName, options); err != nil {
		t.Fatalf("migrate legacy schema: %v", err)
	}
	assertCount(t, db, "category", 29)
	assertCount(t, db, "sub_category", 99)
	assertCount(t, db, "payment_type", 3)
	assertUserCount(t, db, "payment_resource", legacyFixtureUser.UserNo, 3)
	assertUserCount(t, db, "monthly_transaction", legacyFixtureUser.UserNo, 2)
	assertUserCount(t, db, "transaction", legacyFixtureUser.UserNo, 3)

	var preservedCount int64
	if err := db.Table("users").Where("user_no = ? AND user_id = ?", 99, "legacy-preserved-user").Count(&preservedCount).Error; err != nil {
		t.Fatalf("read preserved legacy user: %v", err)
	}
	if preservedCount != 1 {
		t.Fatalf("legacy user was not preserved")
	}
	mustExec(t, db, "INSERT INTO users (user_id) VALUES (?)", "legacy-sequence-user")
	var generatedUserNo uint64
	if err := db.Table("users").Select("user_no").Where("user_id = ?", "legacy-sequence-user").Scan(&generatedUserNo).Error; err != nil {
		t.Fatalf("read legacy generated user number: %v", err)
	}
	if generatedUserNo <= 99 {
		t.Fatalf("legacy generated user number = %d, want greater than 99", generatedUserNo)
	}

	if err := Run(context.Background(), db, databaseName, options); err != nil {
		t.Fatalf("migrate legacy database with existing sample user: %v", err)
	}
	assertUserCount(t, db, "payment_resource", legacyFixtureUser.UserNo, 3)
	assertUserCount(t, db, "monthly_transaction", legacyFixtureUser.UserNo, 2)
	assertUserCount(t, db, "transaction", legacyFixtureUser.UserNo, 3)
}

func assertCount(t *testing.T, db *gorm.DB, table string, want int64) {
	t.Helper()
	var count int64
	if err := db.Table(table).Count(&count).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	if count != want {
		t.Fatalf("%s count = %d, want %d", table, count, want)
	}
}

func mustExec(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatalf("execute %q: %v", query, err)
	}
}

func closeGormDB(db *gorm.DB) {
	sqlDB, err := db.DB()
	if err == nil {
		_ = sqlDB.Close()
	}
}

func exerciseSavings(t *testing.T, db *gorm.DB) {
	ctx := context.Background()
	store := store_postgres.NewSavingsStore(db)
	mustExec(t, db, "INSERT INTO users(user_id,user_no) VALUES ('savings-a',10101),('savings-b',10102)")
	defer mustExec(t, db, "DELETE FROM users WHERE user_no IN (10101,10102)")
	defer mustExec(t, db, "DELETE FROM savings_records WHERE user_no IN (10101,10102)")
	r := savings.Record{RecordedOn: "2026-12-01", Amount: 123, Memo: "貯金"}
	for _, user := range []string{"10101", "10102"} {
		if err := store.Save(ctx, user, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Save(ctx, "10101", r); !errors.Is(err, savings.ErrDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	r.RecordedOn = "2026-11-01"
	r.Amount = -1
	if err := store.Save(ctx, "10101", r); err == nil {
		t.Fatal("negative amount accepted")
	}
	r.Amount = 0
	if err := store.Save(ctx, "10101", r); err != nil {
		t.Fatal(err)
	}
	rows, err := store.List(ctx, "10101")
	if err != nil || len(rows) != 2 || rows[0].Amount != 123 || rows[1].Amount != 0 || rows[0].Memo != "貯金" {
		t.Fatalf("list: %+v %v", rows, err)
	}
	r = rows[0]
	r.Amount = 555
	if err := store.Save(ctx, "10102", r); !errors.Is(err, savings.ErrNotFound) {
		t.Fatalf("cross-user update: %v", err)
	}
	if err := store.Delete(ctx, "10102", r.ID); !errors.Is(err, savings.ErrNotFound) {
		t.Fatalf("cross-user delete: %v", err)
	}
	if err := store.Save(ctx, "10101", r); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "10101", rows[1].ID); err != nil {
		t.Fatal(err)
	}
	rows, err = store.List(ctx, "10101")
	if err != nil || len(rows) != 1 || rows[0] != r {
		t.Fatalf("updated list: %+v %v", rows, err)
	}
}
