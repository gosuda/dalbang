package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.SecureForms = (*App)(nil)

const maxFormReason = 500

// AnswerSecureForm seals a's values into the vault as the item the request
// names and closes the request, in one transaction, unless the request has
// lapsed: then the lapse is recorded and the call fails with ErrExpired.
func (a *agent) AnswerSecureForm(ctx context.Context, p port.Principal, id port.SecureFormID, ans port.SecureFormAnswer) (port.VaultItem, error) {
	var item port.VaultItem

	err := a.closeForm(ctx, p, id, func(ctx context.Context, tx port.RepoTx, req port.SecureFormRequest) (port.SecureFormClosure, error) {
		whose := port.VaultRecord{Owner: p.Account.ID, Task: req.Task}
		if ans.Save {
			whose.Task = ""
		}

		in := port.VaultItemInput{Name: req.Name, Kind: req.Kind, Origins: req.Origins, Username: ans.Username, EnvName: req.EnvName, Values: ans.Values}

		var err error

		item, err = a.newItem(ctx, tx, whose, in)

		return port.SecureFormClosure{Outcome: port.FormSubmitted, Item: item.ID}, err
	})
	if err != nil {
		return port.VaultItem{}, fmt.Errorf("answer secure form: %w", err)
	}

	return item, nil
}

func (a *agent) DeclineSecureForm(ctx context.Context, p port.Principal, id port.SecureFormID) error {
	err := a.closeForm(ctx, p, id, func(context.Context, port.RepoTx, port.SecureFormRequest) (port.SecureFormClosure, error) {
		return port.SecureFormClosure{Outcome: port.FormDeclined}, nil
	})
	if err != nil {
		return fmt.Errorf("decline secure form: %w", err)
	}

	return nil
}

// closeForm closes p's waiting request id as decide says, logs how, and
// wakes the task that waits for it. A request that lapsed is closed as
// expired instead, and closeForm fails with ErrExpired.
func (a *agent) closeForm(ctx context.Context, p port.Principal, id port.SecureFormID,
	decide func(context.Context, port.RepoTx, port.SecureFormRequest) (port.SecureFormClosure, error),
) error {
	var (
		bot    port.BotID
		lapsed bool
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.SecureForm(ctx, id)
		if err != nil {
			return err
		}

		_, b, err := ownedTask(ctx, tx, p, rec.Request.Task)
		if err != nil {
			return fmt.Errorf("secure form %s: %w", id, port.ErrNotFound)
		}

		bot = b.ID

		if err := formClosedBefore(rec); err != nil {
			return err
		}

		c := port.SecureFormClosure{Outcome: port.FormExpired}
		if lapsed = formLapsedAt(rec.Request, time.Now()); !lapsed {
			if c, err = decide(ctx, tx, rec.Request); err != nil {
				return err
			}
		}

		c.ID, c.Task, c.At = id, rec.Request.Task, time.Now()
		if err := tx.CloseSecureForm(ctx, c); err != nil {
			return err
		}

		ended, err := resolve(ctx, tx, about{bot: bot, kind: port.AttentionSecureForm, subject: string(id)})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, sessionStream(p.SessionID), append([]fact{{botStream(bot), c}}, ended...)...)
	})
	if err != nil {
		return err
	}

	a.wake(bot)

	if lapsed {
		return fmt.Errorf("the request lapsed: %w", port.ErrExpired)
	}

	return nil
}

// formClosedBefore fails for a request that has closed: with ErrExpired for
// one its lapse closed, with ErrConflict otherwise.
func formClosedBefore(rec port.SecureFormRecord) error {
	switch {
	case rec.Closure == nil:
		return nil
	case rec.Closure.Outcome == port.FormExpired:
		return fmt.Errorf("the request lapsed: %w", port.ErrExpired)
	default:
		return fmt.Errorf("the request closed already: %w", port.ErrConflict)
	}
}

func formLapsedAt(req port.SecureFormRequest, t time.Time) bool {
	return !req.ExpiresAt.IsZero() && !t.Before(req.ExpiresAt)
}

type secureFormArgs struct {
	Name    port.VaultItemName `json:"name"`
	Kind    port.VaultItemKind `json:"kind"`
	Origins []port.Origin      `json:"origins,omitempty"`
	EnvName string             `json:"env_name,omitempty"`
	Reason  string             `json:"reason"`
}

func (secureFormArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "description": "The name to keep the item under."},
			"kind": {"type": "string", "enum": ["login", "card", "contact", "secure_value", "command_variable"]},
			"origins": {"type": "array", "items": {"type": "string"}, "description": "For every kind but command_variable: the origins, such as https://shop.example.com, the values may be filled at."},
			"env_name": {"type": "string", "description": "For a command_variable: the environment variable a command gets it in, such as API_KEY."},
			"reason": {"type": "string", "description": "Why the task needs it, in a sentence the owner reads."}
		},
		"required": ["name", "kind", "reason"],
		"additionalProperties": false
	}`)
}

func (a secureFormArgs) Validate() error {
	in := port.VaultItemInput{Name: a.Name, Kind: a.Kind, Origins: a.Origins, EnvName: a.EnvName}

	reason := strings.TrimSpace(a.Reason)
	if reason == "" || len(a.Reason) > maxFormReason || strings.ContainsFunc(a.Reason, func(r rune) bool { return r < ' ' }) {
		return errors.Join(in.Validate(), &port.InvalidError{Field: "reason", Reason: fmt.Sprintf("must be one line of at most %d bytes", maxFormReason)})
	}

	return in.Validate()
}

var secureFormTool = typedTool[secureFormArgs]{
	Name: "secure_form",
	Description: "Ask the owner, in a form outside the chat, for a value the vault lacks, such as a login. " +
		"The values go straight into the vault; you never see them, and use the item by name once the owner sent it.",
	Effect: port.EffectWrite,
	run: func(ctx context.Context, env *taskEnv, a secureFormArgs) (toolResult, error) {
		if err := env.formNameFree(ctx, a.Name); err != nil {
			return toolResult{}, err
		}

		c, err := env.r.askSecureForm(ctx, port.SecureFormRequest{
			ID: port.SecureFormID(rand.Text()), Task: env.r.task, Kind: a.Kind, Name: a.Name,
			Origins: a.Origins, EnvName: a.EnvName, Reason: a.Reason,
			ExpiresAt: env.r.origin.CardExpiry(time.Now()),
		})
		if err != nil {
			return toolResult{}, err
		}

		switch c.Outcome {
		case port.FormSubmitted:
			return textResult(fmt.Sprintf("The owner sent the values; use the vault item %q by name.", a.Name)), nil
		case port.FormDeclined:
			return toolResult{}, errors.New("the owner declined to give the values")
		default:
			return toolResult{}, fmt.Errorf("the request closed as %s without values", c.Outcome)
		}
	},
}

// formNameFree fails for a name the owner's answer could not take: one an
// item the task may use holds, which it should use instead, or one a value
// another running task was given holds.
func (env *taskEnv) formNameFree(ctx context.Context, name port.VaultItemName) error {
	return env.r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		usable, err := env.usable(ctx, tx)
		if err != nil {
			return err
		}

		if slices.ContainsFunc(usable, func(rec port.VaultRecord) bool { return rec.Item.Name == name }) {
			return fmt.Errorf("the vault holds an item named %q already; use it", name)
		}

		err = nameFree(ctx, tx, port.VaultRecord{Owner: env.owner, Item: port.VaultItem{Name: name}})
		if errors.As(err, new(*port.InvalidError)) {
			return fmt.Errorf("another task holds a value named %q; ask under another name", name)
		}

		return err
	})
}

// askSecureForm raises req and waits in Waiting for how it closes. A
// request that lapses closes as expired.
func (r *runner) askSecureForm(ctx context.Context, req port.SecureFormRequest) (port.SecureFormClosure, error) {
	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateSecureForm(ctx, req); err != nil {
			return err
		}

		raised, err := r.a.raise(ctx, tx, r.bot, notice{
			kind: port.AttentionSecureForm, subject: string(req.ID), title: func(name string) string { return name + " asks for " + string(req.Name) }, body: req.Reason,
		})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), fact{botStream(r.bot), req}, raised)
	})
	if err != nil {
		return port.SecureFormClosure{}, err
	}

	if err := r.move(ctx, port.TaskStatus{State: port.TaskWaiting}, botStream(r.bot)); err != nil {
		return port.SecureFormClosure{}, err
	}

	return r.awaitForm(ctx, req)
}

// awaitForm waits for the closure of req, which closes as expired when it
// lapses first, and moves the task back to Working.
func (r *runner) awaitForm(ctx context.Context, req port.SecureFormRequest) (port.SecureFormClosure, error) {
	// A request without an expiry never lapses: its nil channel never fires.
	var lapse <-chan time.Time
	if !req.ExpiresAt.IsZero() {
		timer := time.NewTimer(time.Until(req.ExpiresAt))
		defer timer.Stop()

		lapse = timer.C
	}

	for {
		rec, err := r.form(ctx, req.ID)
		if err != nil {
			return port.SecureFormClosure{}, err
		}

		if rec.Closure != nil {
			return *rec.Closure, r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(r.bot))
		}

		if err := r.awaitFormChange(ctx, lapse); err != nil {
			return port.SecureFormClosure{}, err
		}
	}
}

// awaitFormChange waits until a request of the task closes or the one
// waited for lapses, which it records.
func (r *runner) awaitFormChange(ctx context.Context, lapse <-chan time.Time) error {
	select {
	case <-r.decided:
		return nil
	case <-lapse:
		return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
			return r.closeForms(ctx, tx, port.FormExpired)
		})
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (r *runner) form(ctx context.Context, id port.SecureFormID) (port.SecureFormRecord, error) {
	var rec port.SecureFormRecord

	err := r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.SecureForm(ctx, id)

		return err
	})

	return rec, err
}

// closeForms closes every request the task waits for as outcome and logs
// it: the requests a stop, an end or a resume leaves without a waiting call,
// and the one whose lapse came.
func (r *runner) closeForms(ctx context.Context, tx port.RepoTx, outcome port.SecureFormOutcome) error {
	waiting, err := tx.WaitingSecureForms(ctx, r.task)
	if err != nil {
		return err
	}

	facts := make([]fact, 0, len(waiting))

	for _, req := range waiting {
		c := port.SecureFormClosure{ID: req.ID, Task: r.task, Outcome: outcome, At: time.Now()}
		if err := tx.CloseSecureForm(ctx, c); err != nil {
			return err
		}

		ended, err := resolve(ctx, tx, about{bot: r.bot, kind: port.AttentionSecureForm, subject: string(req.ID)})
		if err != nil {
			return err
		}

		facts = append(append(facts, fact{botStream(r.bot), c}), ended...)
	}

	return appendEvents(ctx, tx, botStream(r.bot), facts...)
}

// endVaultUse closes the requests the task still waits for as stopped and
// deletes the values that served only the task, as the task ends.
func (r *runner) endVaultUse(ctx context.Context, tx port.RepoTx) error {
	if err := r.closeForms(ctx, tx, port.FormStopped); err != nil {
		return err
	}

	b, err := tx.Bot(ctx, r.bot)
	if err != nil {
		return err
	}

	items, err := tx.VaultItems(ctx, b.Owner)
	if err != nil {
		return err
	}

	for _, rec := range items {
		if rec.Task != r.task {
			continue
		}

		if err := retireItem(ctx, tx, rec); err != nil {
			return err
		}
	}

	return nil
}
