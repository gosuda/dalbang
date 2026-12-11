package port

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The vault keeps what a bot uses without seeing it (Invariants 1 and 2):
// logins, payment cards, contact details, Secure Form values and command
// variables. A value enters as a Secret, is sealed at once, and leaves the
// server only by reference: filled into a page field by a FormFiller, or
// injected into one command's environment. No answer, event, transcript,
// log or checkpoint holds it, and no route returns it.

type (
	// VaultItemID identifies a vault item; like every ID here it is opaque.
	VaultItemID string
	// VaultItemName is how a person, a card and the model name an item.
	// Each account's names are unique.
	VaultItemName string
)

const maxVaultNameRunes = 100

// Validate rejects a blank, overlong or control-character name.
func (n VaultItemName) Validate() error {
	if err := checkName(string(n)); err != nil {
		return &InvalidError{Field: "name", Reason: fmt.Sprintf("must be non-blank text of at most %d characters", maxVaultNameRunes)}
	}

	return nil
}

// VaultItemKind is what a vault item holds.
type VaultItemKind string

const (
	// VaultLogin: a sign-in for the sites its origins name.
	VaultLogin VaultItemKind = "login"
	// VaultCard: a payment card.
	VaultCard VaultItemKind = "card"
	// VaultContact: a name, address, phone number and email address.
	VaultContact VaultItemKind = "contact"
	// VaultSecureValue: one value a person typed into a Secure Form.
	VaultSecureValue VaultItemKind = "secure_value"
	// VaultCommandVariable: a value a command gets in its environment,
	// such as an API key.
	VaultCommandVariable VaultItemKind = "command_variable"
)

// VaultField names one value of an item.
type VaultField string

// The fields of each kind.
const (
	FieldPassword       VaultField = "password"
	FieldCardNumber     VaultField = "number"
	FieldCardExpiry     VaultField = "expiry"
	FieldCardCode       VaultField = "security_code"
	FieldCardHolder     VaultField = "holder"
	FieldBillingAddress VaultField = "billing_address"
	FieldName           VaultField = "name"
	FieldAddress        VaultField = "address"
	FieldPhone          VaultField = "phone"
	FieldEmail          VaultField = "email"
	FieldValue          VaultField = "value"
)

// kindFields lists, for each kind, its fields and which of them a new item
// must have. A contact needs at least one of its fields instead.
var kindFields = map[VaultItemKind]struct{ fields, required []VaultField }{
	VaultLogin:           {[]VaultField{FieldPassword}, []VaultField{FieldPassword}},
	VaultCard:            {[]VaultField{FieldCardNumber, FieldCardExpiry, FieldCardCode, FieldCardHolder, FieldBillingAddress}, []VaultField{FieldCardNumber, FieldCardExpiry}},
	VaultContact:         {[]VaultField{FieldName, FieldAddress, FieldPhone, FieldEmail}, nil},
	VaultSecureValue:     {[]VaultField{FieldValue}, []VaultField{FieldValue}},
	VaultCommandVariable: {[]VaultField{FieldValue}, []VaultField{FieldValue}},
}

// Validate rejects every other kind.
func (k VaultItemKind) Validate() error {
	if _, ok := kindFields[k]; !ok {
		return &InvalidError{Field: "kind", Reason: "must be login, card, contact, secure_value or command_variable"}
	}

	return nil
}

// Fields returns the fields an item of kind k holds, nil for an unknown
// kind.
func (k VaultItemKind) Fields() []VaultField {
	return slices.Clone(kindFields[k].fields)
}

// Fillable reports whether items of kind k are filled into pages, and so
// carry the origins they may be filled at.
func (k VaultItemKind) Fillable() bool {
	return k != VaultCommandVariable && kindFields[k].fields != nil
}

// VaultValues are the values of one item by field. They are write-only: a
// person sets or replaces them, and nothing reads them back.
type VaultValues map[VaultField]Secret

// Origin is a web origin as a browser serializes it: https://host, with
// :port when the port is not 443, the host a canonical domain as
// CallTarget has it; or http://localhost with an optional port, the one
// plain-HTTP origin browsers treat as secure. A fill compares origins as
// bytes.
type Origin string

const maxOrigins = 20

// Validate rejects anything but a canonical origin.
func (o Origin) Validate() error {
	u, err := url.Parse(string(o))

	switch {
	case err != nil, u.User != nil, u.Path != "", u.RawQuery != "", u.Fragment != "", u.Opaque != "", u.String() != string(o):
	case u.Scheme == "https" && canonicalDomain(u.Hostname()) && canonicalPort(u.Port(), "443"):
		return nil
	case u.Scheme == "http" && u.Hostname() == "localhost" && canonicalPort(u.Port(), "80"):
		return nil
	}

	return &InvalidError{Field: "origins", Reason: "must be origins such as https://example.com, with no path"}
}

func canonicalPort(port, implied string) bool {
	if port == "" {
		return true
	}

	n, err := strconv.ParseUint(port, 10, 16)

	return err == nil && n > 0 && strconv.FormatUint(n, 10) == port && port != implied
}

// VaultItem is a vault item as its owner sees it, and the vault item answer
// of the API: everything but its values, which no field can hold.
type VaultItem struct {
	ID   VaultItemID   `json:"id"`
	Name VaultItemName `json:"name"`
	Kind VaultItemKind `json:"kind"`
	// Origins are the only origins a fillable item is filled at: the origin
	// of the frame that holds the field, not that of the page around it.
	// Every fillable item has at least one; a command variable has none.
	Origins []Origin `json:"origins,omitempty"`
	// Username is a login's user name or email, shown to tell logins apart.
	Username string `json:"username,omitempty"`
	// CardLast4 is the last four digits of a card's number, the only part
	// of a card ever shown.
	CardLast4 string `json:"card_last4,omitempty"`
	// EnvName is the environment variable a command variable is injected
	// as.
	EnvName   string    `json:"env_name,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// VaultItemInput is a vault item as a person writes it. On create, every
// value its kind requires must be given; on update, each value given
// replaces the stored one and each one left out stays, and the kind cannot
// change.
type VaultItemInput struct {
	Name     VaultItemName
	Kind     VaultItemKind
	Origins  []Origin
	Username string
	EnvName  string
	Values   VaultValues
}

const (
	maxSecretBytes   = 4096
	maxUsernameRunes = 254
	maxEnvNameBytes  = 64
)

// MinMaskedBytes is the shortest value the scrubber masks in what a tool
// returns. A mask on a value of a few bytes, such as a card's security code
// or expiry, would itself tell the value: a command that prints every
// three-digit number gets back exactly one line masked. A command variable,
// the one kind of value a command gets, is at least this long, so whatever
// a command prints of it is masked (Invariant 2), and the server refuses a
// shorter value for every other use whose answer can reach the model: a
// mailbox password, an MCP server's token, and the client secret and tokens
// of an OAuth sign-in. A page a shorter value was
// filled into can show it, so the browser tool shows no page text or
// address after such a fill until it opens a page at another site.
const MinMaskedBytes = 8

// Validate checks the shape of every field, values included: only the
// fields of Kind, each within its size and format.
func (in VaultItemInput) Validate() error {
	errs := []error{in.Name.Validate(), in.Kind.Validate()}
	if errs[1] != nil {
		return errors.Join(errs...)
	}

	errs = append(errs, in.checkOrigins(), checkText("username", in.Username, maxUsernameRunes), in.checkEnvName())

	if in.Username != "" && in.Kind != VaultLogin {
		errs = append(errs, &InvalidError{Field: "username", Reason: "only a login has a username"})
	}

	for field, value := range in.Values {
		errs = append(errs, checkValue(in.Kind, field, value))
	}

	return errors.Join(errs...)
}

// RequireValues fails unless in holds every value a new item of its kind
// needs: a contact at least one of its fields.
func (in VaultItemInput) RequireValues() error {
	need := kindFields[in.Kind].required
	if in.Kind == VaultContact && len(in.Values) == 0 {
		return &InvalidError{Field: "values", Reason: "a contact needs at least one value"}
	}

	for _, field := range need {
		if in.Values[field].IsZero() {
			return &InvalidError{Field: "values." + string(field), Reason: "must be given"}
		}
	}

	return nil
}

func (in VaultItemInput) checkOrigins() error {
	switch {
	case !in.Kind.Fillable() && len(in.Origins) > 0:
		return &InvalidError{Field: "origins", Reason: "a command variable is never filled into a page"}
	case in.Kind.Fillable() && (len(in.Origins) == 0 || len(in.Origins) > maxOrigins):
		return &InvalidError{Field: "origins", Reason: fmt.Sprintf("must list 1 to %d origins the item may be filled at", maxOrigins)}
	}

	for _, o := range in.Origins {
		if err := o.Validate(); err != nil {
			return err
		}
	}

	return nil
}

// Reserved environment variables steer the shell, the loader or the
// desktop; a command variable that replaced one would change what the
// command does rather than give it a value.
var reservedEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "PWD", "DISPLAY", "XAUTHORITY", "TERM", "LANG", "IFS"}

func (in VaultItemInput) checkEnvName() error {
	switch {
	case in.Kind != VaultCommandVariable && in.EnvName != "":
		return &InvalidError{Field: "env_name", Reason: "only a command variable has an environment name"}
	case in.Kind != VaultCommandVariable:
		return nil
	}

	return CheckEnvName(in.EnvName)
}

// CheckEnvName accepts the name of a command variable: an uppercase
// identifier of at most 64 bytes that is not reserved and does not start
// with LD_.
func CheckEnvName(name string) error {
	valid := name != "" && len(name) <= maxEnvNameBytes && (name[0] < '0' || name[0] > '9') &&
		!strings.ContainsFunc(name, func(r rune) bool { return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' })

	if !valid || strings.HasPrefix(name, "LD_") || slices.Contains(reservedEnv, name) {
		return &InvalidError{Field: "env_name", Reason: "must be an uppercase name such as API_KEY that is not reserved"}
	}

	return nil
}

// checkValue checks one value against its kind and field. It reads the
// value through Use and puts none of it in the error.
func checkValue(kind VaultItemKind, field VaultField, value Secret) error {
	name := "values." + string(field)
	if !slices.Contains(kindFields[kind].fields, field) {
		return &InvalidError{Field: name, Reason: fmt.Sprintf("is not a field of a %s", kind)}
	}

	return value.Use(func(v []byte) error {
		switch {
		case len(v) == 0:
			return &InvalidError{Field: name, Reason: "must not be empty"}
		case len(v) > maxSecretBytes:
			return &InvalidError{Field: name, Reason: fmt.Sprintf("must be at most %d bytes", maxSecretBytes)}
		case kind == VaultCommandVariable && len(v) < MinMaskedBytes:
			return &InvalidError{Field: name, Reason: fmt.Sprintf("must be at least %d bytes, so what a command prints of it can be masked", MinMaskedBytes)}
		case field == FieldCardNumber && !digits(v, 12, 19):
			return &InvalidError{Field: name, Reason: "must be 12 to 19 digits"}
		case field == FieldCardExpiry && !cardExpiry(v):
			return &InvalidError{Field: name, Reason: "must be MM/YY"}
		}

		return checkText(name, string(v), maxSecretBytes)
	})
}

func digits(v []byte, minLen, maxLen int) bool {
	return len(v) >= minLen && len(v) <= maxLen && !slices.ContainsFunc(v, func(b byte) bool { return b < '0' || b > '9' })
}

func cardExpiry(v []byte) bool {
	month, year, ok := bytes.Cut(v, []byte("/"))
	if !ok || !digits(month, 2, 2) || !digits(year, 2, 2) {
		return false
	}

	m := (month[0]-'0')*10 + month[1] - '0'

	return m >= 1 && m <= 12
}

// Sealed is a value encrypted with age (filippo.io/age v1.4.0): an age v1
// file, binary, as age.Encrypt writes it. Storage keeps vault values and
// wrapped keys only as Sealed, and refuses bytes without the age header, so
// plaintext cannot be stored by mistake.
type Sealed []byte

// ageHeader opens every age v1 file (C2SP age, the intro line of
// filippo.io/age/internal/format).
const ageHeader = "age-encryption.org/v1\n"

// Validate refuses bytes that are not an age v1 file.
func (s Sealed) Validate() error {
	if !bytes.HasPrefix(s, []byte(ageHeader)) {
		return errors.New("sealed bytes must be an age v1 file")
	}

	return nil
}

// VaultRecord is a vault item as storage keeps it: whose it is, the item
// and its values sealed to its owner's key, in the encoding internal/app
// chooses.
type VaultRecord struct {
	Owner AccountID
	// Task, when set, is the one task a Secure Form value serves because the
	// person did not save it to the vault. Such an item is listed nowhere
	// and is deleted when its task ends.
	Task   TaskID
	Item   VaultItem
	Values Sealed
}

// AccountKeyRecord is an account's vault key as storage keeps it.
//
// Each account has its own age post-quantum identity, an *age.HybridIdentity
// (ML-KEM-768 with X25519) from age.GenerateHybridIdentity. The account's
// vault values and its computer's checkpoints are sealed with age.Encrypt to
// that identity's Recipient() and opened with age.Decrypt and the identity.
// Storage keeps the identity's String form, AGE-SECRET-KEY-PQ-1..., only
// sealed with age.Encrypt to the server's recipient. The server's identity
// comes from the server's configuration as an AGE-SECRET-KEY-PQ-1 string that
// age.ParseHybridIdentity reads, never from storage; its Recipient() wraps
// every account key. A server without its identity cannot open any vault.
type AccountKeyRecord struct {
	Account   AccountID
	Wrapped   Sealed
	CreatedAt time.Time
}

// Vault is how a person keeps the items their bots use. Values are
// write-only: no use case returns them. An item that is not p's fails as an
// unknown one does, with ErrNotFound.
type Vault interface {
	// ListVaultItems returns p's saved items by name: every item but the
	// Secure Form values that serve one task.
	ListVaultItems(ctx context.Context, p Principal) ([]VaultItem, error)

	// CreateVaultItem seals in's values to p's key and stores the item. A
	// value its kind requires and in lacks fails with an *InvalidError; a
	// name p uses already, with ErrConflict.
	CreateVaultItem(ctx context.Context, p Principal, in VaultItemInput) (VaultItem, error)

	// UpdateVaultItem replaces the name, origins, username and environment
	// name of p's item id, and each value in gives; the other values stay.
	// A kind other than the item's fails with an *InvalidError for kind; a
	// name another of p's items uses, with ErrConflict.
	UpdateVaultItem(ctx context.Context, p Principal, id VaultItemID, in VaultItemInput) (VaultItem, error)

	// DeleteVaultItem deletes p's item id and its values.
	DeleteVaultItem(ctx context.Context, p Principal, id VaultItemID) error
}

// SecureFormID identifies a Secure Form request; like every ID here it is
// opaque.
type SecureFormID string

// SecureFormRequest asks the person, through a form in a client, for the
// values of one vault item a task needs. It is the payload of
// secure_form.requested and holds no value: the person types the values into
// the client, the client sends them with AnswerSecureForm, and they go
// straight into the vault, sealed, never into the chat or the model's
// context.
type SecureFormRequest struct {
	ID   SecureFormID  `json:"form_id"`
	Task TaskID        `json:"task_id"`
	Kind VaultItemKind `json:"kind"`
	// Name is the name the item is kept under.
	Name VaultItemName `json:"name"`
	// Origins are where a fillable item may be filled; the form shows them.
	Origins []Origin `json:"origins,omitempty"`
	// EnvName is a command variable's environment name.
	EnvName string `json:"env_name,omitempty"`
	// Reason says why the task asks, in the model's words.
	Reason string `json:"reason"`
	// ExpiresAt is set as ApprovalCard.ExpiresAt is, by the task's origin.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// SecureFormAnswer is what a person types into a Secure Form.
type SecureFormAnswer struct {
	Username string
	Values   VaultValues
	// Save keeps the item in the vault for later tasks. Without it the item
	// serves only the task that asked, and is deleted when that task ends.
	Save bool
}

// SecureFormOutcome says how a Secure Form request closed.
type SecureFormOutcome string

const (
	// FormSubmitted: the person sent the values, now in the vault.
	FormSubmitted SecureFormOutcome = "submitted"
	// FormDeclined: the person declined to give them.
	FormDeclined SecureFormOutcome = "declined"
	// FormExpired: the request lapsed undecided.
	FormExpired SecureFormOutcome = "expired"
	// FormStopped: the task stopped or ended while the request waited.
	FormStopped SecureFormOutcome = "stopped"
)

// SecureFormClosure is how a request closed, and the payload of
// secure_form.closed with the request's ID and task.
type SecureFormClosure struct {
	ID      SecureFormID      `json:"form_id"`
	Task    TaskID            `json:"task_id"`
	Outcome SecureFormOutcome `json:"outcome"`
	// Item is the vault item a submission made; empty for the others.
	Item VaultItemID `json:"item_id,omitempty"`
	At   time.Time   `json:"at"`
}

// Validate refuses an unknown outcome, and an item on any outcome but a
// submission or none on a submission.
func (c SecureFormClosure) Validate() error {
	switch {
	case !slices.Contains([]SecureFormOutcome{FormSubmitted, FormDeclined, FormExpired, FormStopped}, c.Outcome):
		return &InvalidError{Field: "outcome", Reason: "must be submitted, declined, expired or stopped"}
	case (c.Outcome == FormSubmitted) != (c.Item != ""):
		return &InvalidError{Field: "item_id", Reason: "a submission names the item it made, and nothing else does"}
	default:
		return nil
	}
}

// SecureFormRecord is a request as storage keeps it, with how it closed,
// nil while it waits.
type SecureFormRecord struct {
	Request SecureFormRequest
	Closure *SecureFormClosure
}

// SecureForms is how a person answers the Secure Form requests of their
// bots. The first answer wins, as for approval cards. A request that is
// not p's fails as an unknown one does, with ErrNotFound.
type SecureForms interface {
	// AnswerSecureForm seals a's values to p's key as the item the request
	// names, closes the request as submitted in the same transaction, and
	// returns the item. A request that closed already fails with
	// ErrConflict, and one that lapsed with ErrExpired. Values the request's
	// kind requires and a lacks fail with an *InvalidError; a name p uses
	// already for a saved item, with ErrConflict.
	AnswerSecureForm(ctx context.Context, p Principal, id SecureFormID, a SecureFormAnswer) (VaultItem, error)

	// DeclineSecureForm closes p's request as declined, and fails as
	// AnswerSecureForm does on a closed or lapsed one.
	DeclineSecureForm(ctx context.Context, p Principal, id SecureFormID) error
}

// The ways a fill refuses. Each leaves the page unsubmitted.
var (
	// ErrFillTarget: a selector names no field, or more than one, across
	// every frame of the tab.
	ErrFillTarget = errors.New("a selector must name exactly one input field in the tab")
	// ErrFillOrigin: the frame that holds a field, or the submit element, is
	// not at an origin the item allows.
	ErrFillOrigin = errors.New("the field's frame is not at an origin the vault item allows")
	// ErrFillNavigated: a frame that holds a field, or the tab, navigated
	// between the origin check and the submit.
	ErrFillNavigated = errors.New("the page navigated during the fill, so nothing was submitted")
)

// FillRequest fills one vault item's values into fields of the active tab
// and submits them.
type FillRequest struct {
	// Origins is the item's allowlist.
	Origins []Origin
	Fields  []FillField
	// Submit is the CSS selector of the element whose click submits the
	// form.
	Submit string
	// Document is the top-level document, as BrowserTab.Document names it,
	// that the fill writes into. A fill that finds the tab in front showing
	// another document aborts with ErrFillNavigated, so a value reaches only
	// the document whose screenshots the caller holds back, and only the tab
	// that has this document, the one BrowserTab.ID names.
	Document string
}

// FillField is one value to fill and the CSS selector of its input field.
type FillField struct {
	// Field is the vault field the value comes from, which decides the
	// elements it may go into.
	Field    VaultField
	Selector string
	Value    Secret
}

// FillTarget is what a filler reads of the element a selector names: its
// tag name in upper case, as the DOM gives it, and its type and
// autocomplete attributes as the page wrote them.
type FillTarget struct {
	Tag, Type, Autocomplete string
}

// lineInputTypes are the input types that hold one line of text a person
// types; the empty type is text.
var lineInputTypes = []string{"", "text", "email", "tel", "number", "password"}

// FitsInto reports whether a value of f may be filled into t. A password
// goes only into a password input, which the page masks; a card's security
// code goes into a password input or a one-line input marked cc-csc; an
// address may also go into a textarea; and every value into a one-line
// input of a type a person types it in. So the selector a model picked
// never puts a value into a post, a search box or a hidden field.
func (f VaultField) FitsInto(t FillTarget) bool {
	typ := strings.ToLower(t.Type)
	line := t.Tag == "INPUT" && slices.Contains(lineInputTypes, typ)

	switch f {
	case FieldPassword:
		return t.Tag == "INPUT" && typ == "password"
	case FieldCardCode:
		return line && (typ == "password" || slices.Contains(strings.Fields(strings.ToLower(t.Autocomplete)), "cc-csc"))
	case FieldAddress, FieldBillingAddress:
		return line || t.Tag == "TEXTAREA"
	default:
		return line
	}
}

// FormFiller fills vault values into the computer's browser by reference
// (Invariant 1), implemented by internal/out/cdp beside Browser. FillForm
// runs one sequence:
//
//  1. It resolves each selector across every frame of the active tab, and
//     fails with ErrFillTarget unless it names exactly one element, which
//     its field FitsInto.
//  2. It reads the origin of the frame that holds each field, and of the one
//     that holds the submit element: the origin of that frame's own
//     document, as the browser serializes it, never the top page's. Unless
//     each is one of Origins, it fails with ErrFillOrigin before filling
//     anything. An opaque origin, such as a sandboxed frame's, matches none.
//  3. It fills each field as typed input, setting the field's value and
//     never an attribute, so the page's markup and Browser.ReadPage never
//     show it, and masks the field on screen first, as a password input
//     is, so no screenshot shows it; then it clicks the submit element.
//     The page itself can still show what it was given (MinMaskedBytes).
//  4. If the tab or a frame from step 2 navigates after step 2 and before
//     the click, it clears the fields it filled and fails with
//     ErrFillNavigated, submitting nothing. If the click fails, it clears
//     the fields it filled too, so no value stays on the page unsent.
//
// The value of a filled field is never read back: Browser offers no script
// evaluation, and nothing it returns holds a field's value.
type FormFiller interface {
	FillForm(ctx context.Context, req FillRequest) error
}

// SecretVar is one command variable for one command: the command uses the
// value through its environment, and the model never sees it (Invariant 2).
// A call that carries one always asks first, whatever the rules say, since
// the command can print the value; and the caller scrubs the command's
// output of the value, in plaintext and its common encodings, before
// anything reads it.
type SecretVar struct {
	Name  string
	Value Secret
}

// Environ returns the environment of s: Env, then each secret as
// Name=value. It refuses a secret whose name is invalid or also set in Env,
// so no secret is silently shadowed or shadows a setting.
func (s ExecSpec) Environ() ([]string, error) {
	env := slices.Clip(s.Env)

	for _, v := range s.Secrets {
		if err := CheckEnvName(v.Name); err != nil {
			return nil, fmt.Errorf("secret variable: %w", err)
		}

		if slices.ContainsFunc(s.Env, func(kv string) bool { return strings.HasPrefix(kv, v.Name+"=") }) {
			return nil, fmt.Errorf("secret variable %s is also set in the environment", v.Name)
		}

		if err := v.Value.Use(func(value []byte) error {
			env = append(env, v.Name+"="+string(value))

			return nil
		}); err != nil {
			return nil, err
		}
	}

	return env, nil
}

// CheckpointSealer seals the checkpoints of one account's computer
// (Invariant 1): internal/app makes it from the account's key, sealing with
// age.Encrypt to the identity's Recipient() and opening with age.Decrypt.
// The host writes a checkpoint to disk only through Seal, keeps each
// account's checkpoints apart and never deduplicates them across accounts,
// and DiscardCheckpoint deletes them on Reset and Destroy.
type CheckpointSealer interface {
	// Seal returns a writer that seals what is written to it into dst. The
	// checkpoint is whole only once Close succeeds.
	Seal(dst io.Writer) (io.WriteCloser, error)

	// Open returns the plaintext of src, which Seal wrote for the same
	// account; it fails for anything else.
	Open(src io.Reader) (io.Reader, error)
}
