package dal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) CreateRule(ctx context.Context, rec port.RuleRecord) error {
	scope, err := ruleScope(rec)
	if err != nil {
		return fmt.Errorf("create rule %s: %w", rec.ID, err)
	}

	if _, err := t.exec(ctx, `INSERT INTO rules (id, owner, kind, scope, created_at) VALUES (?, ?, ?, ?, ?)`,
		string(rec.ID), string(rec.Owner), string(rec.Kind), scope, timeText(rec.CreatedAt)); err != nil {
		return fmt.Errorf("create rule %s: %w", rec.ID, err)
	}

	return nil
}

// ruleScope returns the JSON the scope column keeps of rec's, and refuses a
// rule that breaks port.RuleInput.Validate. The refusal is a storage
// failure, so it does not pass on Validate's invalid code: the record was
// the app's, not a client's.
func ruleScope(rec port.RuleRecord) (string, error) {
	if (port.RuleInput{Kind: rec.Kind, Scope: rec.Scope}).Validate() != nil {
		return "", fmt.Errorf("rule %s breaks port.RuleInput.Validate", rec.ID)
	}

	scope, err := json.Marshal(rec.Scope)

	return string(scope), err
}

const ruleColumns = `id, owner, kind, scope, created_at`

func scanRule(row scanner) (port.RuleRecord, error) {
	var (
		rec   port.RuleRecord
		scope string
	)

	if err := row.Scan(&rec.ID, &rec.Owner, &rec.Kind, &scope, timeColumn(&rec.CreatedAt)); err != nil {
		return port.RuleRecord{}, err
	}

	return rec, json.Unmarshal([]byte(scope), &rec.Scope)
}

func (t *tx) Rule(ctx context.Context, id port.RuleID) (port.RuleRecord, error) {
	rec, err := scanRule(t.sql.QueryRowContext(ctx, `SELECT `+ruleColumns+` FROM rules WHERE id = ?`, string(id)))
	if err != nil {
		return port.RuleRecord{}, fmt.Errorf("rule %s: %w", id, classify(err))
	}

	return rec, nil
}

// Rules sorts in Go, for the reason Bots does.
func (t *tx) Rules(ctx context.Context, owner port.AccountID) ([]port.RuleRecord, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+ruleColumns+` FROM rules WHERE owner = ?`, string(owner))
	recs, err := scanAll(rows, err, scanRule)
	if err != nil {
		return nil, fmt.Errorf("rules of %s: %w", owner, err)
	}

	slices.SortFunc(recs, func(a, b port.RuleRecord) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return recs, nil
}

func (t *tx) UpdateRule(ctx context.Context, rec port.RuleRecord) error {
	var one int
	if err := t.sql.QueryRowContext(ctx, `SELECT 1 FROM rules WHERE id = ?`, string(rec.ID)).Scan(&one); err != nil {
		return fmt.Errorf("update rule %s: %w", rec.ID, classify(err))
	}

	scope, err := ruleScope(rec)
	if err != nil {
		return fmt.Errorf("update rule %s: %w", rec.ID, err)
	}

	if _, err := t.exec(ctx, `UPDATE rules SET kind = ?, scope = ? WHERE id = ?`, string(rec.Kind), scope, string(rec.ID)); err != nil {
		return fmt.Errorf("update rule %s: %w", rec.ID, err)
	}

	return nil
}

func (t *tx) DeleteRule(ctx context.Context, id port.RuleID) error {
	return t.deleteRow(ctx, `DELETE FROM rules WHERE id = ?`, "rule", string(id))
}

// deleteRow runs a delete of one row by key and fails with ErrNotFound when
// there was none.
func (t *tx) deleteRow(ctx context.Context, query, what, key string) error {
	n, err := t.exec(ctx, query, key)
	if err != nil {
		return fmt.Errorf("delete %s %s: %w", what, key, err)
	}

	if n == 0 {
		return fmt.Errorf("delete %s %s: %w", what, key, port.ErrNotFound)
	}

	return nil
}

func (t *tx) CreateAccountKey(ctx context.Context, rec port.AccountKeyRecord) error {
	if _, err := t.exec(ctx, `INSERT INTO vault_keys (account, wrapped, created_at) VALUES (?, ?, ?)`,
		string(rec.Account), []byte(rec.Wrapped), timeText(rec.CreatedAt)); err != nil {
		return fmt.Errorf("create vault key of %s: %w", rec.Account, err)
	}

	return nil
}

func (t *tx) AccountKey(ctx context.Context, account port.AccountID) (port.AccountKeyRecord, error) {
	rec := port.AccountKeyRecord{Account: account}

	err := t.sql.QueryRowContext(ctx, `SELECT wrapped, created_at FROM vault_keys WHERE account = ?`, string(account)).
		Scan(&rec.Wrapped, timeColumn(&rec.CreatedAt))
	if err != nil {
		return port.AccountKeyRecord{}, fmt.Errorf("vault key of %s: %w", account, classify(err))
	}

	return rec, nil
}

const vaultColumns = `id, owner, name, kind, origins, username, card_last4, env_name, task, created_at, updated_at, sealed`

func (t *tx) CreateVaultItem(ctx context.Context, rec port.VaultRecord) error {
	it := rec.Item

	origins, err := originsJSON(it.Origins)
	if err != nil {
		return fmt.Errorf("create vault item %s: %w", it.ID, err)
	}

	if _, err := t.exec(ctx, `INSERT INTO vault_items (`+vaultColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(it.ID), string(rec.Owner), string(it.Name), string(it.Kind), origins, it.Username, it.CardLast4, it.EnvName,
		nullText(string(rec.Task)), timeText(it.CreatedAt), timeText(it.UpdatedAt), []byte(rec.Values)); err != nil {
		return fmt.Errorf("create vault item %s: %w", it.ID, err)
	}

	return nil
}

func scanVault(row scanner) (port.VaultRecord, error) {
	var (
		rec     port.VaultRecord
		origins string
		task    sql.NullString
	)

	it := &rec.Item
	if err := row.Scan(&it.ID, &rec.Owner, &it.Name, &it.Kind, &origins, &it.Username, &it.CardLast4, &it.EnvName, &task,
		timeColumn(&it.CreatedAt), timeColumn(&it.UpdatedAt), &rec.Values); err != nil {
		return port.VaultRecord{}, err
	}

	rec.Task = port.TaskID(task.String)

	return rec, json.Unmarshal([]byte(origins), &it.Origins)
}

func (t *tx) VaultItem(ctx context.Context, id port.VaultItemID) (port.VaultRecord, error) {
	rec, err := scanVault(t.sql.QueryRowContext(ctx, `SELECT `+vaultColumns+` FROM vault_items WHERE id = ?`, string(id)))
	if err != nil {
		return port.VaultRecord{}, fmt.Errorf("vault item %s: %w", id, classify(err))
	}

	return rec, nil
}

// VaultItems orders by name in SQL: a TEXT column in the default BINARY
// collation compares as bytes, which is the order the port names.
func (t *tx) VaultItems(ctx context.Context, owner port.AccountID) ([]port.VaultRecord, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+vaultColumns+` FROM vault_items WHERE owner = ? ORDER BY name`, string(owner))
	recs, err := scanAll(rows, err, scanVault)
	if err != nil {
		return nil, fmt.Errorf("vault items of %s: %w", owner, err)
	}

	return recs, nil
}

func (t *tx) UpdateVaultItem(ctx context.Context, rec port.VaultRecord) error {
	it := rec.Item

	origins, err := originsJSON(it.Origins)
	if err != nil {
		return fmt.Errorf("update vault item %s: %w", it.ID, err)
	}

	n, err := t.exec(ctx, `
		UPDATE vault_items SET name = ?, origins = ?, username = ?, card_last4 = ?, env_name = ?, task = ?, updated_at = ?,
			sealed = ?
		WHERE id = ?`,
		string(it.Name), origins, it.Username, it.CardLast4, it.EnvName, nullText(string(rec.Task)), timeText(it.UpdatedAt),
		[]byte(rec.Values), string(it.ID))
	if err != nil {
		return fmt.Errorf("update vault item %s: %w", it.ID, err)
	}

	if n == 0 {
		return fmt.Errorf("update vault item %s: %w", it.ID, port.ErrNotFound)
	}

	return nil
}

func (t *tx) DeleteVaultItem(ctx context.Context, id port.VaultItemID) error {
	return t.deleteRow(ctx, `DELETE FROM vault_items WHERE id = ?`, "vault item", string(id))
}

func (t *tx) RetireVaultValues(ctx context.Context, owner port.AccountID, sealed port.Sealed) error {
	if _, err := t.exec(ctx, `INSERT INTO vault_retired (owner, sealed) VALUES (?, ?)`, string(owner), []byte(sealed)); err != nil {
		return fmt.Errorf("retire vault values of %s: %w", owner, err)
	}

	return nil
}

func (t *tx) RetiredVaultValues(ctx context.Context, owner port.AccountID) ([]port.Sealed, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT sealed FROM vault_retired WHERE owner = ? ORDER BY seq`, string(owner))
	sealed, err := scanAll(rows, err, func(row scanner) (port.Sealed, error) {
		var s port.Sealed

		return s, row.Scan(&s)
	})
	if err != nil {
		return nil, fmt.Errorf("retired vault values of %s: %w", owner, err)
	}

	return sealed, nil
}

// originsJSON encodes origins as the JSON array the column keeps, [] for
// none.
func originsJSON(origins []port.Origin) (string, error) {
	if origins == nil {
		origins = []port.Origin{}
	}

	b, err := json.Marshal(origins)

	return string(b), err
}

func (t *tx) CreateSecureForm(ctx context.Context, req port.SecureFormRequest) error {
	origins, err := originsJSON(req.Origins)
	if err != nil {
		return fmt.Errorf("create secure form %s: %w", req.ID, err)
	}

	if _, err := t.exec(ctx, `
		INSERT INTO secure_forms (id, task, kind, name, origins, env_name, reason, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		string(req.ID), string(req.Task), string(req.Kind), string(req.Name), origins, req.EnvName, req.Reason,
		timeOrNull(req.ExpiresAt)); err != nil {
		return fmt.Errorf("create secure form %s: %w", req.ID, err)
	}

	return nil
}

const secureFormColumns = `id, task, kind, name, origins, env_name, reason, expires_at, outcome, item, closed_at`

func (t *tx) SecureForm(ctx context.Context, id port.SecureFormID) (port.SecureFormRecord, error) {
	rec, err := scanSecureForm(t.sql.QueryRowContext(ctx, `SELECT `+secureFormColumns+` FROM secure_forms WHERE id = ?`, string(id)))
	if err != nil {
		return port.SecureFormRecord{}, fmt.Errorf("secure form %s: %w", id, classify(err))
	}

	return rec, nil
}

func (t *tx) WaitingSecureForms(ctx context.Context, task port.TaskID) ([]port.SecureFormRequest, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+secureFormColumns+` FROM secure_forms WHERE task = ? AND outcome IS NULL ORDER BY id`, string(task))

	recs, err := scanAll(rows, err, scanSecureForm)
	if err != nil {
		return nil, fmt.Errorf("waiting secure forms of task %s: %w", task, err)
	}

	reqs := make([]port.SecureFormRequest, len(recs))
	for i, rec := range recs {
		reqs[i] = rec.Request
	}

	return reqs, nil
}

func scanSecureForm(row scanner) (port.SecureFormRecord, error) {
	var (
		rec                            port.SecureFormRecord
		origins                        string
		expires, outcome, item, closed sql.NullString
	)

	req := &rec.Request
	if err := row.Scan(&req.ID, &req.Task, &req.Kind, &req.Name, &origins, &req.EnvName, &req.Reason, &expires, &outcome, &item, &closed); err != nil {
		return port.SecureFormRecord{}, err
	}

	if err := json.Unmarshal([]byte(origins), &req.Origins); err != nil {
		return port.SecureFormRecord{}, err
	}

	if err := scanTimeOrNull(expires, &req.ExpiresAt); err != nil {
		return port.SecureFormRecord{}, err
	}

	if outcome.Valid {
		c := port.SecureFormClosure{ID: req.ID, Task: req.Task, Outcome: port.SecureFormOutcome(outcome.String), Item: port.VaultItemID(item.String)}
		if err := timeColumn(&c.At).Scan(closed.String); err != nil {
			return port.SecureFormRecord{}, err
		}

		rec.Closure = &c
	}

	return rec, nil
}

func (t *tx) CloseSecureForm(ctx context.Context, c port.SecureFormClosure) error {
	var (
		task   port.TaskID
		closed bool
	)

	if err := t.sql.QueryRowContext(ctx, `SELECT task, outcome IS NOT NULL FROM secure_forms WHERE id = ?`, string(c.ID)).
		Scan(&task, &closed); err != nil {
		return fmt.Errorf("close secure form %s: %w", c.ID, classify(err))
	}

	switch {
	case closed:
		return fmt.Errorf("close secure form %s: already closed: %w", c.ID, port.ErrConflict)
	case c.Validate() != nil || c.Task != task:
		return fmt.Errorf("close secure form %s: the closure breaks port.SecureFormClosure.Validate or names another task", c.ID)
	}

	if _, err := t.exec(ctx, `UPDATE secure_forms SET outcome = ?, item = ?, closed_at = ? WHERE id = ?`,
		string(c.Outcome), nullText(string(c.Item)), timeText(c.At), string(c.ID)); err != nil {
		return fmt.Errorf("close secure form %s: %w", c.ID, err)
	}

	return nil
}

// nullText binds s, or NULL for an empty s.
func nullText(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// timeOrNull binds t as timeText does, or NULL for the zero time.
func timeOrNull(t time.Time) sql.NullString {
	if t.IsZero() {
		return sql.NullString{}
	}

	return sql.NullString{String: timeText(t), Valid: true}
}

// scanTimeOrNull reads what timeOrNull bound into *t.
func scanTimeOrNull(text sql.NullString, t *time.Time) error {
	if !text.Valid {
		*t = time.Time{}

		return nil
	}

	return timeColumn(t).Scan(text.String)
}

// jsonOrNull binds the JSON of *v, or NULL for a nil v.
func jsonOrNull[T any](v *T) (sql.NullString, error) {
	if v == nil {
		return sql.NullString{}, nil
	}

	b, err := json.Marshal(v)

	return sql.NullString{String: string(b), Valid: true}, err
}

// unmarshalNull reads what jsonOrNull bound into *dst.
func unmarshalNull[T any](text sql.NullString, dst **T) error {
	if !text.Valid {
		*dst = nil

		return nil
	}

	v := new(T)
	if err := json.Unmarshal([]byte(text.String), v); err != nil {
		return err
	}

	*dst = v

	return nil
}
