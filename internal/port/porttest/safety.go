package porttest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// safetyChecks are the contracts of the stores approvals and the vault keep
// their state in.
var safetyChecks = []check{
	{"RuleRoundTrip", checkRuleRoundTrip},
	{"RulesOldestFirstPerOwner", checkRulesOldestFirstPerOwner},
	{"RuleUpdateKeepsOwner", checkRuleUpdateKeepsOwner},
	{"RuleRefusesInvalid", checkRuleRefusesInvalid},
	{"AccountKeyOnce", checkAccountKeyOnce},
	{"VaultItemRoundTrip", checkVaultItemRoundTrip},
	{"VaultNamesUniquePerOwner", checkVaultNamesUniquePerOwner},
	{"VaultUpdateKeepsOwnerKind", checkVaultUpdateKeepsOwnerKind},
	{"VaultRefusesPlaintext", checkVaultRefusesPlaintext},
	{"VaultTaskMustBeStored", checkVaultTaskMustBeStored},
	{"VaultRetiredValuesStay", checkVaultRetiredValuesStay},
	{"SecureFormFirstClosureWins", checkSecureFormFirstClosureWins},
	{"SecureFormRefusesBadClosure", checkSecureFormRefusesBadClosure},
	{"RaceToCloseSecureForm", checkRaceToCloseSecureForm},
	{"WaitingSecureFormsOfTask", checkWaitingSecureFormsOfTask},
}

// sealed returns fresh bytes shaped as an age v1 file, which storage takes
// without decrypting.
func sealed() port.Sealed {
	return port.Sealed("age-encryption.org/v1\n-> mlkem768x25519 " + rand.Text())
}

var webScope = port.RuleScope{Tool: "browser", Target: port.TargetPattern{Kind: port.TargetDomain, Value: "example.com"}}

func newRule(id port.RuleID, owner port.AccountID, kind port.RuleKind, at time.Time) port.RuleRecord {
	return port.RuleRecord{ID: id, Owner: owner, Kind: kind, Scope: webScope, CreatedAt: at}
}

func createRule(rec port.RuleRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateRule(ctx, rec) }
}

func ruleOf(id port.RuleID) func(ctx context.Context, tx port.RepoTx) (port.RuleRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.RuleRecord, error) { return tx.Rule(ctx, id) }
}

func rulesOf(owner port.AccountID) func(ctx context.Context, tx port.RepoTx) ([]port.RuleRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.RuleRecord, error) { return tx.Rules(ctx, owner) }
}

func equalRules(t *testing.T, what string, got, want []port.RuleRecord) {
	t.Helper()

	utc := func(recs []port.RuleRecord) []port.RuleRecord {
		out := slices.Clone(recs)
		for i := range out {
			out[i].CreatedAt = out[i].CreatedAt.UTC()
		}

		return out
	}

	if !slices.Equal(utc(got), utc(want)) {
		t.Errorf("%s = %+v, want %+v", what, got, want)
	}
}

// checkApprovalCardWhole: a card comes back with its vault item, review,
// taint and scope, a card without an expiry keeps none, and an always_allow
// decision keeps the rule it saved.
func checkApprovalCardWhole(t *testing.T, repo port.Repo) {
	call := newCall(addTask(t, repo).ID, "call-1")
	card := newCard(call)
	card.VaultItem = "Work email"
	card.Review = &port.AutoReview{Verdict: port.ReviewAsk, Reason: "It sends mail outside the company."}
	card.Taint = "read https://example.com/inbox"
	card.Scope = &port.RuleScope{Tool: "send_mail", Target: port.TargetPattern{Kind: port.TargetRecipient, Value: "@example.com"}}
	card.ExpiresAt = time.Time{}

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateToolCall(ctx, call), tx.CreateApproval(ctx, card))
	})
	equalApproval(t, "card", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card})

	got := read(t, repo, approvalOf(card.ID))
	got.Card.Review.Reason, got.Card.Scope.Tool = "changed", "changed"
	equalApproval(t, "card after changing a read", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card})

	always := port.CardDecision{Verdict: port.VerdictAlwaysAllow, Source: port.DecidedByPerson, At: created, Rule: "rule-saved"}
	commit(t, repo, decide(card.ID, always))
	equalApproval(t, "card allowed always", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card, Decision: &always})
}

// checkRuleRoundTrip: a rule comes back whole, a taken ID conflicts, a
// missing rule is not found and a rule of a missing account is refused;
// a deleted rule is gone.
func checkRuleRoundTrip(t *testing.T, repo port.Repo) {
	owner := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	rec := newRule("rule-1", owner, port.RuleAskFirst, created)
	commit(t, repo, createRule(rec))

	equalRules(t, "rule", []port.RuleRecord{read(t, repo, ruleOf(rec.ID))}, []port.RuleRecord{rec})
	failsWith(t, repo, port.ErrConflict, createRule(rec))
	failsWith(t, repo, port.ErrNotFound, onlyErr(ruleOf("rule-missing")))
	refused(t, repo, "CreateRule for a missing account", createRule(newRule("rule-2", "acc-missing", port.RuleAllow, created)))

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteRule(ctx, rec.ID) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(ruleOf(rec.ID)))
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteRule(ctx, rec.ID) })
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateRule(ctx, rec) })
}

// checkRulesOldestFirstPerOwner: an owner's rules come oldest first, ties by
// ID's byte order, whatever order they were stored in and whatever zone
// their times carry; other owners' rules are not listed.
func checkRulesOldestFirstPerOwner(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	late := newRule("rule-a", ada, port.RuleAllow, created.Add(time.Nanosecond).In(time.FixedZone("KST", 9*60*60)))
	tieB := newRule("rule-c", ada, port.RuleAskFirst, created)
	tieA := newRule("rule-b", ada, port.RuleAllow, created)
	other := newRule("rule-d", bob, port.RuleAllow, created.Add(-time.Hour))

	for _, rec := range []port.RuleRecord{late, tieB, other, tieA} {
		commit(t, repo, createRule(rec))
	}

	equalRules(t, "rules of ada", read(t, repo, rulesOf(ada)), []port.RuleRecord{tieA, tieB, late})
	if got := read(t, repo, rulesOf("acc-missing")); len(got) != 0 {
		t.Errorf("rules of a missing owner = %+v, want none", got)
	}
}

// checkRuleUpdateKeepsOwner: an update replaces kind and scope only.
func checkRuleUpdateKeepsOwner(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	rec := newRule("rule-1", ada, port.RuleAllow, created)
	commit(t, repo, createRule(rec))

	update := rec
	update.Owner, update.CreatedAt, update.Kind = "acc-other", created.Add(time.Hour), port.RuleAskFirst
	update.Scope = port.RuleScope{Effect: port.EffectGated}
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateRule(ctx, update) })

	want := rec
	want.Kind, want.Scope = update.Kind, update.Scope
	equalRules(t, "updated rule", []port.RuleRecord{read(t, repo, ruleOf(rec.ID))}, []port.RuleRecord{want})
}

// checkRuleRefusesInvalid: storage refuses a rule whose kind or scope breaks
// RuleInput.Validate, on create and on update, and keeps what it had.
func checkRuleRefusesInvalid(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	rec := newRule("rule-1", ada, port.RuleAllow, created)
	commit(t, repo, createRule(rec))

	for _, bad := range []port.RuleRecord{
		{ID: "rule-2", Owner: ada, Kind: "maybe", Scope: webScope, CreatedAt: created},
		{ID: "rule-2", Owner: ada, Kind: port.RuleAllow, CreatedAt: created},
		{ID: "rule-2", Owner: ada, Kind: port.RuleAllow, Scope: port.RuleScope{Target: port.TargetPattern{Kind: port.TargetDomain, Value: "Example.COM"}}, CreatedAt: created},
	} {
		refused(t, repo, "CreateRule of an invalid rule", createRule(bad))

		bad.ID = rec.ID
		refused(t, repo, "UpdateRule to an invalid rule", func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateRule(ctx, bad) })
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(ruleOf("rule-2")))
	equalRules(t, "rule after refusals", []port.RuleRecord{read(t, repo, ruleOf(rec.ID))}, []port.RuleRecord{rec})
}

func keyOf(account port.AccountID) func(ctx context.Context, tx port.RepoTx) (port.AccountKeyRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.AccountKeyRecord, error) {
		return tx.AccountKey(ctx, account)
	}
}

func createKey(rec port.AccountKeyRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateAccountKey(ctx, rec) }
}

// checkAccountKeyOnce: an account's key comes back as stored, a second key
// conflicts and keeps the first, and storage refuses a key that is not
// sealed or names a missing account.
func checkAccountKeyOnce(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	failsWith(t, repo, port.ErrNotFound, onlyErr(keyOf(ada)))

	rec := port.AccountKeyRecord{Account: ada, Wrapped: sealed(), CreatedAt: created}
	commit(t, repo, createKey(rec))
	failsWith(t, repo, port.ErrConflict, createKey(port.AccountKeyRecord{Account: ada, Wrapped: sealed(), CreatedAt: created}))

	got := read(t, repo, keyOf(ada))
	if got.Account != ada || string(got.Wrapped) != string(rec.Wrapped) || !got.CreatedAt.Equal(created) {
		t.Errorf("key = %+v, want %+v", got, rec)
	}

	got.Wrapped[len(got.Wrapped)-1]++
	if again := read(t, repo, keyOf(ada)); string(again.Wrapped) != string(rec.Wrapped) {
		t.Error("changing a read key changed the stored key")
	}

	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	refused(t, repo, "a plaintext key", createKey(port.AccountKeyRecord{Account: bob, Wrapped: port.Sealed("AGE-SECRET-KEY-PQ-1" + rand.Text()), CreatedAt: created}))
	refused(t, repo, "a key of a missing account", createKey(port.AccountKeyRecord{Account: "acc-missing", Wrapped: sealed(), CreatedAt: created}))
}

func newItem(id port.VaultItemID, owner port.AccountID, name port.VaultItemName) port.VaultRecord {
	return port.VaultRecord{
		Item: port.VaultItem{
			ID: id, Owner: owner, Name: name, Kind: port.VaultLogin,
			Origins:   []port.Origin{"https://example.com", "https://login.example.com:8443"},
			Username:  "ada@example.com",
			CreatedAt: created, UpdatedAt: created,
		},
		Values: sealed(),
	}
}

func createItem(rec port.VaultRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateVaultItem(ctx, rec) }
}

func updateItem(rec port.VaultRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateVaultItem(ctx, rec) }
}

func itemOf(id port.VaultItemID) func(ctx context.Context, tx port.RepoTx) (port.VaultRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.VaultRecord, error) { return tx.VaultItem(ctx, id) }
}

func itemsOf(owner port.AccountID) func(ctx context.Context, tx port.RepoTx) ([]port.VaultRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.VaultRecord, error) {
		return tx.VaultItems(ctx, owner)
	}
}

func equalItem(t *testing.T, what string, got, want port.VaultRecord) {
	t.Helper()

	equal(t, what, flatItem(got), flatItem(want))
}

// flatVaultRecord is a vault record in a comparable form, its times in UTC.
type flatVaultRecord struct {
	id                                port.VaultItemID
	owner                             port.AccountID
	name                              port.VaultItemName
	kind                              port.VaultItemKind
	origins, username, last4, envName string
	task                              port.TaskID
	created, updated                  time.Time
	values                            string
}

func flatItem(rec port.VaultRecord) flatVaultRecord {
	it := rec.Item

	return flatVaultRecord{
		id: it.ID, owner: it.Owner, name: it.Name, kind: it.Kind, origins: fmt.Sprint(it.Origins), username: it.Username,
		last4: it.CardLast4, envName: it.EnvName, task: it.Task, created: it.CreatedAt.UTC(), updated: it.UpdatedAt.UTC(),
		values: string(rec.Values),
	}
}

// checkVaultItemRoundTrip: an item comes back whole, a change to a read changes nothing stored, and a deleted item is gone.
func checkVaultItemRoundTrip(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	rec := newItem("item-1", ada, "Work email")
	rec.Item.CardLast4, rec.Item.EnvName = "4242", "API_KEY"
	commit(t, repo, createItem(rec))

	equalItem(t, "item", read(t, repo, itemOf(rec.Item.ID)), rec)

	got := read(t, repo, itemOf(rec.Item.ID))
	got.Item.Origins[0], got.Values[len(got.Values)-1] = "https://changed.example", 0
	equalItem(t, "item after changing a read", read(t, repo, itemOf(rec.Item.ID)), rec)

	failsWith(t, repo, port.ErrConflict, createItem(rec))
	failsWith(t, repo, port.ErrNotFound, onlyErr(itemOf("item-missing")))
	refused(t, repo, "CreateVaultItem for a missing account", createItem(newItem("item-2", "acc-missing", "Other")))

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteVaultItem(ctx, rec.Item.ID) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(itemOf(rec.Item.ID)))
	failsWith(t, repo, port.ErrNotFound, updateItem(rec))
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteVaultItem(ctx, rec.Item.ID) })
}

// checkVaultNamesUniquePerOwner: one owner cannot use a name twice, on
// create or by renaming, while another owner may use it; an owner's items
// list by name in byte order, and only theirs.
func checkVaultNamesUniquePerOwner(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	work, bank := newItem("item-1", ada, "work"), newItem("item-2", ada, "Bank")
	commit(t, repo, createItem(work))
	commit(t, repo, createItem(bank))
	commit(t, repo, createItem(newItem("item-3", bob, "work")))

	failsWith(t, repo, port.ErrConflict, createItem(newItem("item-4", ada, "work")))
	renamed := bank
	renamed.Item.Name = "work"
	failsWith(t, repo, port.ErrConflict, updateItem(renamed))

	got := read(t, repo, itemsOf(ada))
	if len(got) != 2 {
		t.Fatalf("items of ada = %+v, want Bank and work", got)
	}
	equalItem(t, "first item", got[0], bank)
	equalItem(t, "second item", got[1], work)

	if none := read(t, repo, itemsOf("acc-missing")); len(none) != 0 {
		t.Errorf("items of a missing owner = %+v, want none", none)
	}
}

// checkVaultUpdateKeepsOwnerKind: an update replaces everything but the
// owner, the kind and the creation time.
func checkVaultUpdateKeepsOwnerKind(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	rec := newItem("item-1", ada, "Work email")
	commit(t, repo, createItem(rec))

	update := rec
	update.Item.Owner, update.Item.Kind, update.Item.CreatedAt = "acc-other", port.VaultCard, created.Add(time.Hour)
	update.Item.Name, update.Item.Origins, update.Item.Username = "Personal email", []port.Origin{"https://mail.example.org"}, "ada@example.org"
	update.Item.UpdatedAt, update.Values = created.Add(2*time.Hour), sealed()
	commit(t, repo, updateItem(update))

	want := update
	want.Item.Owner, want.Item.Kind, want.Item.CreatedAt = rec.Item.Owner, rec.Item.Kind, rec.Item.CreatedAt
	equalItem(t, "updated item", read(t, repo, itemOf(rec.Item.ID)), want)
}

// checkVaultRefusesPlaintext: storage refuses values that are not an age
// file, on create and update, and keeps what it had.
func checkVaultRefusesPlaintext(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	rec := newItem("item-1", ada, "Work email")
	commit(t, repo, createItem(rec))

	for _, plain := range []port.Sealed{nil, port.Sealed(rand.Text()), port.Sealed("age-encryption.org/v1")} {
		bad := newItem("item-2", ada, "Other")
		bad.Values = plain
		refused(t, repo, "CreateVaultItem of plaintext", createItem(bad))

		bad.Item = rec.Item
		refused(t, repo, "UpdateVaultItem to plaintext", updateItem(bad))
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(itemOf("item-2")))
	equalItem(t, "item after refusals", read(t, repo, itemOf(rec.Item.ID)), rec)
}

// checkVaultRetiredValuesStay: values retired from the vault come back for
// their owner alone, in the order kept, and only sealed values are kept.
func checkVaultRetiredValuesStay(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	first, second := newItem("item-1", ada, "One").Values, newItem("item-2", ada, "Two").Values
	second[len(second)-1] ^= 1

	retire := func(owner port.AccountID, sealed port.Sealed) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.RetireVaultValues(ctx, owner, sealed) }
	}
	retired := func(owner port.AccountID) func(ctx context.Context, tx port.RepoTx) ([]port.Sealed, error) {
		return func(ctx context.Context, tx port.RepoTx) ([]port.Sealed, error) {
			return tx.RetiredVaultValues(ctx, owner)
		}
	}

	commit(t, repo, retire(ada, first))
	commit(t, repo, retire(ada, second))
	refused(t, repo, "RetireVaultValues of plaintext", retire(ada, port.Sealed(rand.Text())))
	refused(t, repo, "RetireVaultValues for a missing account", retire("acc-missing", first))

	if got := read(t, repo, retired(ada)); len(got) != 2 || !bytes.Equal(got[0], first) || !bytes.Equal(got[1], second) {
		t.Errorf("ada's retired values = %d values, want the two she retired, in order", len(got))
	}

	if got := read(t, repo, retired(bob)); len(got) != 0 {
		t.Errorf("bob's retired values = %d values, want none", len(got))
	}
}

// checkVaultTaskMustBeStored: an item that serves one task names a stored
// one, and keeps it.
func checkVaultTaskMustBeStored(t *testing.T, repo port.Repo) {
	task := addTask(t, repo)
	owner := read(t, repo, botOf(task.Bot)).Owner

	rec := newItem("item-1", owner, "Form value")
	rec.Item.Task = task.ID
	commit(t, repo, createItem(rec))
	equalItem(t, "item of a task", read(t, repo, itemOf(rec.Item.ID)), rec)

	orphan := newItem("item-2", owner, "Other")
	orphan.Item.Task = "task-missing"
	refused(t, repo, "CreateVaultItem for a missing task", createItem(orphan))

	rec.Item.Task = "task-missing"
	refused(t, repo, "UpdateVaultItem to a missing task", updateItem(rec))
}

func newForm(task port.TaskID) port.SecureFormRequest {
	return port.SecureFormRequest{
		ID: "form-1", Task: task, Kind: port.VaultLogin, Name: "Shop login",
		Origins: []port.Origin{"https://shop.example.com"}, Reason: "The shop asks for a sign-in.",
	}
}

func formOf(id port.SecureFormID) func(ctx context.Context, tx port.RepoTx) (port.SecureFormRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.SecureFormRecord, error) {
		return tx.SecureForm(ctx, id)
	}
}

func closeForm(c port.SecureFormClosure) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CloseSecureForm(ctx, c) }
}

func addForm(t *testing.T, repo port.Repo) port.SecureFormRequest {
	t.Helper()

	req := newForm(addTask(t, repo).ID)
	req.ExpiresAt = created.Add(port.BackgroundCardLifetime)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSecureForm(ctx, req) })

	return req
}

func equalForm(t *testing.T, what string, got, want port.SecureFormRecord) {
	t.Helper()

	equal(t, what, flatForm(got), flatForm(want))
}

// flatSecureForm is a secure form record in a comparable form, its times in
// UTC.
type flatSecureForm struct {
	id                       port.SecureFormID
	task                     port.TaskID
	kind                     port.VaultItemKind
	name                     port.VaultItemName
	origins, envName, reason string
	expires                  time.Time
	closure                  port.SecureFormClosure
	closed                   bool
}

func flatForm(rec port.SecureFormRecord) flatSecureForm {
	req := rec.Request
	f := flatSecureForm{
		id: req.ID, task: req.Task, kind: req.Kind, name: req.Name, origins: fmt.Sprint(req.Origins), envName: req.EnvName,
		reason: req.Reason, expires: req.ExpiresAt.UTC(), closed: rec.Closure != nil,
	}

	if f.closed {
		f.closure = *rec.Closure
		f.closure.At = rec.Closure.At.UTC()
	}

	return f
}

// checkSecureFormFirstClosureWins: a request comes back whole and waiting;
// the first closure is kept and a second conflicts; a request without an
// expiry keeps none; a request of a missing task is refused.
func checkSecureFormFirstClosureWins(t *testing.T, repo port.Repo) {
	req := addForm(t, repo)
	equalForm(t, "new request", read(t, repo, formOf(req.ID)), port.SecureFormRecord{Request: req})

	first := port.SecureFormClosure{ID: req.ID, Task: req.Task, Outcome: port.FormSubmitted, Item: "item-1", At: created}
	commit(t, repo, closeForm(first))
	failsWith(t, repo, port.ErrConflict, closeForm(port.SecureFormClosure{ID: req.ID, Task: req.Task, Outcome: port.FormDeclined, At: created}))
	equalForm(t, "closed request", read(t, repo, formOf(req.ID)), port.SecureFormRecord{Request: req, Closure: &first})

	failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSecureForm(ctx, req) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(formOf("form-missing")))
	failsWith(t, repo, port.ErrNotFound, closeForm(port.SecureFormClosure{ID: "form-missing", Task: req.Task, Outcome: port.FormDeclined, At: created}))

	chat := newForm(req.Task)
	chat.ID = "form-chat"
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSecureForm(ctx, chat) })
	equalForm(t, "request without expiry", read(t, repo, formOf(chat.ID)), port.SecureFormRecord{Request: chat})

	orphan := newForm("task-missing")
	orphan.ID = "form-orphan"
	refused(t, repo, "CreateSecureForm for a missing task", func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateSecureForm(ctx, orphan)
	})
}

// checkWaitingSecureFormsOfTask: a task's waiting requests come back in the
// byte order of ID, without its closed ones or another task's, and a task
// with none, stored or not, has an empty list.
func checkWaitingSecureFormsOfTask(t *testing.T, repo port.Repo) {
	first := addTask(t, repo)
	task, otherTask := first.ID, port.TaskID("task-2")
	commit(t, repo, createTask(newTask(otherTask, first.Bot, port.TaskDone)))

	forms := make([]port.SecureFormRequest, 4)
	for i, id := range []port.SecureFormID{"form-c", "form-a", "form-b", "form-d"} {
		forms[i] = newForm(task)
		forms[i].ID = id
	}
	forms[3].Task = otherTask

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		var errs []error
		for _, req := range forms {
			errs = append(errs, tx.CreateSecureForm(ctx, req))
		}

		return errors.Join(errs...)
	})
	commit(t, repo, closeForm(port.SecureFormClosure{ID: "form-b", Task: task, Outcome: port.FormDeclined, At: created}))

	waiting := func(task port.TaskID) []flatSecureForm {
		reqs := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.SecureFormRequest, error) {
			return tx.WaitingSecureForms(ctx, task)
		})

		flat := make([]flatSecureForm, len(reqs))
		for i, req := range reqs {
			flat[i] = flatForm(port.SecureFormRecord{Request: req})
		}

		return flat
	}

	for _, tt := range []struct {
		task port.TaskID
		want []port.SecureFormRequest
	}{
		{task, []port.SecureFormRequest{forms[1], forms[0]}},
		{otherTask, []port.SecureFormRequest{forms[3]}},
		{"task-missing", nil},
	} {
		want := make([]flatSecureForm, len(tt.want))
		for i, req := range tt.want {
			want[i] = flatForm(port.SecureFormRecord{Request: req})
		}

		if got := waiting(tt.task); !slices.Equal(got, want) {
			t.Errorf("WaitingSecureForms(%s) = %+v, want %+v", tt.task, got, want)
		}
	}
}

// checkSecureFormRefusesBadClosure: storage refuses a closure that breaks
// its Validate or names another task, and the request stays waiting.
func checkSecureFormRefusesBadClosure(t *testing.T, repo port.Repo) {
	req := addForm(t, repo)

	for _, c := range []port.SecureFormClosure{
		{ID: req.ID, Task: req.Task, Outcome: port.FormSubmitted, At: created},
		{ID: req.ID, Task: req.Task, Outcome: port.FormDeclined, Item: "item-1", At: created},
		{ID: req.ID, Task: req.Task, Outcome: "lost", At: created},
		{ID: req.ID, Task: "task-other", Outcome: port.FormDeclined, At: created},
	} {
		refused(t, repo, "closure "+string(c.Outcome), closeForm(c))
	}

	equalForm(t, "request after refusals", read(t, repo, formOf(req.ID)), port.SecureFormRecord{Request: req})
}

// checkRaceToCloseSecureForm: devices answering one request at once, each
// after reading it waiting, leave one closure, the winner's.
func checkRaceToCloseSecureForm(t *testing.T, repo port.Repo) {
	req := addForm(t, repo)
	closures := make([]port.SecureFormClosure, racers)
	for i := range closures {
		closures[i] = port.SecureFormClosure{ID: req.ID, Task: req.Task, Outcome: port.FormDeclined, At: created.Add(time.Duration(i) * time.Second)}
		if i%2 == 0 {
			closures[i].Outcome, closures[i].Item = port.FormSubmitted, port.VaultItemID(rand.Text())
		}
	}

	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			rec, err := tx.SecureForm(ctx, req.ID)
			if err != nil {
				return err
			}
			if rec.Closure != nil {
				return port.ErrConflict
			}

			return tx.CloseSecureForm(ctx, closures[i])
		}
	})

	winner := oneWins(t, errs, port.ErrConflict)
	equalForm(t, "closed request", read(t, repo, formOf(req.ID)), port.SecureFormRecord{Request: req, Closure: &closures[winner]})
}
