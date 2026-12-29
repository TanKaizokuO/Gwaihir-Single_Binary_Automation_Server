package web

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// This file is the contract between the screens and the rest of the program.
// The screens never see the database or the engine, only these views.
//
// Rules for an implementation:
//   - Return ErrNotFound (wrapped is fine) for an id that does not exist.
//   - Return a *FormError when the user can fix the input, and a *UserError when
//     an action is refused for a reason worth showing. Any other error becomes
//     a 500 page and its text goes to the log only.
//   - A zero time.Time means "never" or "not known".
//   - Lists are newest first unless the method says otherwise.
//   - Every method may be called from many goroutines at once.

// ErrNotFound means that the thing asked for does not exist.
var ErrNotFound = errors.New("not found")

// UserError is a refusal in words that can be shown to the user as they are.
type UserError struct{ Message string }

func (e *UserError) Error() string { return e.Message }

// FormError lists what is wrong with submitted input. Field is the name of the
// form field, or "" for the form as a whole. Option problems use the option's
// name, as agent.Problem does.
type FormError struct{ Problems []agent.Problem }

func (e *FormError) Error() string {
	if len(e.Problems) == 0 {
		return "invalid input"
	}
	return e.Problems[0].Message
}

// Backend is everything the web package needs.
type Backend interface {
	Accounts
	Overview
	Agents
	Runs
	Events
	Scenarios
	Credentials
	Settings
	Public
}

// Ref names something the page links to.
type Ref struct {
	ID   int64
	Name string
}

// Page asks for one page of a list by id. With Before set, return the newest
// rows with an id below it. With After set, return the rows just above it,
// still newest first. With neither, return the newest rows. Never use OFFSET.
type Page struct {
	Before, After int64
	Limit         int
}

// Paged is one page of a list, newest first. Older and Newer say whether there
// are rows beyond each end.
type Paged[T any] struct {
	Items        []T
	Older, Newer bool
}

// ---- Accounts and sessions ----

// User is a person who can sign in.
type User struct {
	ID   int64
	Name string
}

// Accounts holds the admin account and the sessions.
type Accounts interface {
	// NeedsSetup reports whether there is no account yet. It is called often
	// until it first returns false, then never again.
	NeedsSetup(ctx context.Context) (bool, error)
	// SetupTokenValid compares the one-time token from the terminal in constant
	// time. It is false once an account exists.
	SetupTokenValid(ctx context.Context, token string) (bool, error)
	// CreateAdmin makes the first account and uses up the token, in one
	// transaction. It returns ErrNotFound if the token is wrong or used.
	CreateAdmin(ctx context.Context, token, name, password string) (User, error)
	// CheckPassword returns ErrNotFound for a wrong name or a wrong password,
	// and takes the same time for both. The web package limits the attempts.
	CheckPassword(ctx context.Context, name, password string) (User, error)
	// ChangePassword returns a *FormError on field "current" if the old
	// password is wrong. It ends every session of the user except keepSession.
	ChangePassword(ctx context.Context, user int64, current, next, keepSession string) error

	// Sessions are stored by the SHA-256 of the cookie, in hex. The backend
	// never sees the cookie itself.
	SaveSession(ctx context.Context, hash string, user int64, expires time.Time) error
	// SessionUser returns ErrNotFound for an unknown or expired session.
	SessionUser(ctx context.Context, hash string) (User, error)
	DeleteSession(ctx context.Context, hash string) error
}

// ---- Home ----

// AttentionKind says why something is on the Home list.
type AttentionKind string

// The reasons, most urgent first.
const (
	NeedsFailing     AttentionKind = "failing"     // the last run failed
	NeedsCredential  AttentionKind = "credential"  // a named credential is missing
	NeedsReplacement AttentionKind = "placeholder" // the type is not supported
	NeedsLook        AttentionKind = "quiet"       // found nothing for unusually long
)

// Attention is one line of "what needs attention".
type Attention struct {
	Kind  AttentionKind
	Agent Ref
	Since time.Time
	// Text is one line: the error, the credential's name, or how long the
	// agent used to take between events. It may be empty.
	Text string
	// Run is the failed run, if there is one.
	Run int64
}

// Upcoming is a planned check.
type Upcoming struct {
	Agent Ref
	At    time.Time
}

// Home is the first screen.
type Home struct {
	// Notice is a problem of the whole server, such as a full disk. Usually "".
	Notice    string
	Attention []Attention // most urgent first, at most about 50
	Latest    []EventRow  // about 10
	Upcoming  []Upcoming  // the next checks, soonest first, about 6
	// Agents are all agents by name, Links those between them, and Scenarios
	// the scenarios of each agent that is in one: the map is made of them.
	Agents    []AgentRow
	Links     []Link
	Scenarios map[int64][]Ref
}

// Overview serves the Home screen and the server's own state.
type Overview interface {
	Home(ctx context.Context) (Home, error)
	// Zone is the time zone of schedules and of every time shown. It is called
	// many times per page, so it must not read the database.
	Zone() *time.Location
	// Health returns an error if the server cannot do its work. It backs
	// /healthz and must be fast.
	Health(ctx context.Context) error
}

// ---- Agents ----

// AgentState is the state shown in words.
type AgentState string

// The states. Exactly one applies: check them in this order.
const (
	Unsupported AgentState = "unsupported" // a placeholder
	Disabled    AgentState = "disabled"
	Failing     AgentState = "failing" // the last finished run failed
	Waiting     AgentState = "waiting" // enabled, but has never run
	Working     AgentState = "working"
)

// AgentRow is an agent in a list.
type AgentRow struct {
	ID    int64
	Name  string
	Type  string // without "Agents::"
	State AgentState
	// Since is when the state began. It is used for Failing.
	Since    time.Time
	Running  bool // a run is going on now
	Schedule string
	LastRun  time.Time
	LastID   int64     // the id of the last run, 0 if it is gone or there was none
	Error    string    // of the last run, for Failing
	NextRun  time.Time // zero if disabled or without a schedule
	Creates  bool      // its type makes events, or is not known
	// Events24h counts the events made in the last 24 hours.
	Events24h int
}

// AgentFilter narrows the agent list. The web package filters by state itself,
// because it shows how many agents are in each state.
type AgentFilter struct {
	Scenario int64  // 0 for all
	Query    string // part of the name, any case; "" for all
}

// AgentView is one agent with everything its page shows.
type AgentView struct {
	AgentRow
	Info                 agent.TypeInfo // zero for a placeholder
	Options              string         // JSON; for a placeholder the original agent
	MemorySize           int            // bytes, 0 if empty
	KeepEvents           time.Duration  // 0 is forever
	PropagateImmediately bool
	Created, Updated     time.Time
	Scenarios            []Ref
	Tags                 map[int64]Colours // of the tags, by scenario
	Sources              []AgentRow        // agents whose events it receives
	Receivers            []AgentRow        // agents that receive its events
	Controllers          []AgentRow        // agents that can run or disable it
	Controls             []AgentRow        // agents that it can run or disable
	// Address is the public path of a webhook or feed, starting with "/users/",
	// or "". It holds the secret.
	Address string
	// Backlog is how many events wait for an agent that is off.
	Backlog int
	// Hosts are the outside hosts named in the options, as far as known.
	Hosts []string
}

// AgentForm is an agent as the edit form sends it. ID is 0 for a new agent.
type AgentForm struct {
	ID                   int64
	Type                 string // cannot change once saved
	Name                 string
	Schedule             string // Huginn's name, such as "every_1h", or ""
	Disabled             bool
	KeepEvents           time.Duration
	PropagateImmediately bool
	Options              string // JSON text, exactly as typed
	Sources, Receivers   []int64
	Scenarios            []int64
}

// DryRunRequest asks for a run that saves and sends nothing.
type DryRunRequest struct {
	// Form is the agent to run, saved or not. If Form.ID is set and Form.Type
	// is empty, run the saved agent.
	Form AgentForm
	// Event is a received event as a JSON object, or "". EventID takes a stored
	// event instead. With neither, a receiving agent uses the newest event it
	// got.
	Event   string
	EventID int64
	// Reuse is DryRunResult.Reuse of an earlier dry run: pages fetched then are
	// used again. If it has expired, fetch again.
	Reuse string
	// CallModel lets an AI step really call its model.
	CallModel bool
}

// WouldDo is one thing a dry run held back.
type WouldDo struct {
	Kind    string // "mail" or "request"
	Summary string // "Email to 2 people: Daily digest", "POST https://..."
	Detail  string // headers and body as plain text
}

// DryRunResult is what a dry run did. A failed run is a result with Error set,
// not a Go error.
type DryRunResult struct {
	Started    time.Time
	Took       time.Duration
	HTTPStatus int
	Matches    []Match
	Events     []*value.Map // events it would make
	Would      []WouldDo
	Log        []LogLine
	Memory     string // the new memory as JSON, "" if unchanged
	Error      string
	// Reuse names the fetched pages; Fetched is when they were really fetched.
	Reuse   string
	Fetched time.Time
}

// Agents lists, shows and changes agents.
type Agents interface {
	// Agents returns all matching agents by name, without paging.
	Agents(ctx context.Context, f AgentFilter) ([]AgentRow, error)
	Agent(ctx context.Context, id int64) (AgentView, error)
	// Links returns every link between agents.
	Links(ctx context.Context) ([]Link, error)
	// Memberships returns the scenarios of every agent that is in one, by name.
	Memberships(ctx context.Context) (map[int64][]Ref, error)
	// CountAgentEvents is for the page that confirms a deletion.
	CountAgentEvents(ctx context.Context, id int64) (int, error)

	// RunAgent queues a check and returns its run at once. It returns a
	// *UserError if the agent is disabled, or running already.
	RunAgent(ctx context.Context, id int64) (run int64, err error)
	SetAgentDisabled(ctx context.Context, id int64, disabled bool) error
	// EnableSkipping turns an agent on without the events that arrived while it
	// was off.
	EnableSkipping(ctx context.Context, id int64) error
	// DuplicateAgent makes a disabled copy with new secrets and no memory.
	DuplicateAgent(ctx context.Context, id int64) (copy int64, err error)
	ClearMemory(ctx context.Context, id int64) error
	// DeleteAgent also deletes the agent's events and runs.
	DeleteAgent(ctx context.Context, id int64) error

	// AgentForm loads an agent for editing.
	AgentForm(ctx context.Context, id int64) (AgentForm, error)
	// SaveAgent creates or updates. It returns a *FormError if the options are
	// not valid; the form then keeps what was typed.
	SaveAgent(ctx context.Context, f AgentForm) (id int64, err error)
	DryRun(ctx context.Context, r DryRunRequest) (DryRunResult, error)
}

// ---- Runs ----

// RunStatus is the state of a run.
type RunStatus string

// The run states.
const (
	RunQueued   RunStatus = "queued"
	RunRunning  RunStatus = "running"
	RunOK       RunStatus = "ok"
	RunRetrying RunStatus = "retrying" // failed, will be tried again at RetryAt
	RunFailed   RunStatus = "failed"
)

// Match is how many times one extractor matched.
type Match struct {
	Name  string
	Count int
}

// RunRow is a run in a list.
type RunRow struct {
	ID         int64
	Agent      Ref
	Kind       string // the type of the agent
	Status     RunStatus
	Trigger    string // agent.Trigger's text: "check", "receive" or "web"
	Queued     time.Time
	Started    time.Time // zero while queued
	Took       time.Duration
	HTTPStatus int     // the last answer, 0 if nothing was fetched
	Matches    []Match // in the order of the options
	Created    int     // events made
	Received   int     // events handled
	Error      string  // "" unless it failed
	Warning    string  // such as "matched nothing"
}

// LogLine is one line of a run's log.
type LogLine struct {
	At    time.Time
	Level agent.Level
	Text  string
}

// RunView is one run with its log.
type RunView struct {
	RunRow
	Attempt int       // 1 for the first try
	RetryAt time.Time // set while Status is RunRetrying
	// CanRetry shows the Retry button: the run failed and its events are kept.
	CanRetry bool
	// Fix is a suggested fix. If it is "", the web package looks for one by the
	// text of the error.
	Fix    string
	Log    []LogLine  // oldest first
	Events []EventRow // events it made, at most about 50
	Inputs []EventRow // events it received, at most about 50
}

// RunSlot sums up the runs that started in one stretch of time.
type RunSlot struct {
	Slot                  int // 0 is the first after the start
	Runs, Failed, Created int
}

// Runs shows runs.
type Runs interface {
	AgentRuns(ctx context.Context, agent int64, p Page) (Paged[RunRow], error)
	// RunHistory divides the time since from into slots of this width and
	// returns those with runs, oldest first.
	RunHistory(ctx context.Context, agent int64, from time.Time, width time.Duration) ([]RunSlot, error)
	// RunHistories is RunHistory for all agents at once, by their id. It may be
	// a few seconds old.
	RunHistories(ctx context.Context, from time.Time, width time.Duration) (map[int64][]RunSlot, error)
	Run(ctx context.Context, id int64) (RunView, error)
	// RetryRun queues the same work again and returns the new run.
	RetryRun(ctx context.Context, id int64) (run int64, err error)
}

// ---- Events ----

// EventRow is an event in a list.
type EventRow struct {
	ID    int64
	Agent Ref    // the agent that made it
	Kind  string // the type of that agent
	At    time.Time
	// Summary is one line about the payload. Use Summarize.
	Summary string
}

// TrailStep is an event before or after another one. Depth is the number of
// steps between them, starting at 1.
type TrailStep struct {
	EventRow
	Depth int
}

// EventView is one event.
type EventView struct {
	EventRow
	Payload *value.Map
	Expires time.Time // zero is never
	Run     int64     // the run that made it, 0 if it is gone
	// Before are the events that led to this one, the most distant first.
	Before []TrailStep
	// After are the events that came out of this one, depth first, so that each
	// event follows the one that caused it.
	After []TrailStep
	// TrailCut says that Before or After was cut off. About 50 each is plenty.
	TrailCut bool
	// Handled are the runs that received this event.
	Handled []RunRow
}

// EventFilter narrows the event list.
type EventFilter struct {
	Agent int64 // 0 for all
	Page
}

// Events shows events.
type Events interface {
	Events(ctx context.Context, f EventFilter) (Paged[EventRow], error)
	Event(ctx context.Context, id int64) (EventView, error)
	// ReemitEvent saves a copy with a new id and passes it to the receivers.
	ReemitEvent(ctx context.Context, id int64) (copy int64, err error)
}

// ---- Scenarios ----

// ScenarioRow is a scenario in a list.
type ScenarioRow struct {
	Colours          // of its tag
	ID               int64
	Name             string
	Description      string // plain text or Markdown: show it escaped
	Agents           int
	Enabled          int
	Failing          int
	Unsupported      int
	Created, Updated time.Time
}

// Link is a line of the diagram.
type Link struct {
	From, To int64
	Control  bool // From can run or disable To; no events pass
}

// ScenarioView is one scenario with what the diagram needs.
type ScenarioView struct {
	ScenarioRow
	GUID      string
	SourceURL string
	Members   []AgentRow
	Links     []Link // only links with both ends in Members
	Backlog   int    // events that wait for members that are off
}

// ScenarioForm creates or renames a scenario. ID is 0 for a new one.
type ScenarioForm struct {
	ID          int64
	Name        string
	Description string
	Agents      []int64
}

// Export is a scenario file ready to download.
type Export struct {
	Filename string
	JSON     []byte
	// Warnings are shown before the download: likely secrets in the options,
	// agents that Huginn does not know.
	Warnings []string
}

// ImportSource is what the user gave: exactly one of the two.
type ImportSource struct {
	JSON []byte
	URL  string
}

// Verdict is the import report's answer for one agent.
type Verdict string

// The verdicts.
const (
	ImportWorks       Verdict = "works"
	ImportChanged     Verdict = "changed"
	ImportNeedsYou    Verdict = "needs-you"
	ImportUnsupported Verdict = "unsupported"
)

// Change is one field that is not taken over as it stands, or that differs from
// the agent already here.
type Change struct {
	Field    string // such as "options.extract.title.path"
	Old, New string
	Why      string
}

// ImportAgent is one agent of the report.
type ImportAgent struct {
	GUID     string
	Name     string
	Type     string
	Verdict  Verdict
	Changes  []Change // rewritten by the import
	Problems []agent.Problem
	// Warnings are worth knowing and do not stop the agent from working.
	Warnings []string
	// Existing is the agent here with the same guid, or a zero Ref.
	Existing Ref
	// Differences compares it with Existing: Old is here, New is in the file.
	Differences []Change
}

// NeededCredential is a credential that an import uses.
type NeededCredential struct {
	Name   string
	Exists bool
}

// ImportReport is made before anything changes.
type ImportReport struct {
	// Token names the parsed file, kept by the backend for about an hour.
	Token       string
	Name        string
	Description string
	Existing    Ref // the scenario here with the same guid, or a zero Ref
	Agents      []ImportAgent
	Hosts       []string // every outside host that is contacted
	Credentials []NeededCredential
	// Secrets are options that look like secrets, as "agent: option".
	Secrets []string
}

// ImportChoice confirms an import.
type ImportChoice struct {
	Token string
	Start bool // enable the agents at once
	// Keep lists the guids of agents whose version here wins.
	Keep []string
	// KeepFields names, by guid, the single fields that stay as they are here.
	// They are the Field of the report's Differences.
	KeepFields map[string][]string
}

// NewAddress is a webhook or feed address that changed with the import.
type NewAddress struct {
	Agent Ref
	Path  string
}

// ImportResult is the page after an import.
type ImportResult struct {
	Scenario  Ref
	Created   int
	Updated   int
	Kept      int
	Addresses []NewAddress
}

// Scenarios lists, imports and exports scenarios.
type Scenarios interface {
	// Scenarios returns all scenarios by name.
	Scenarios(ctx context.Context) ([]ScenarioRow, error)
	Scenario(ctx context.Context, id int64) (ScenarioView, error)
	SaveScenario(ctx context.Context, f ScenarioForm) (id int64, err error)
	// DeleteScenario keeps the agents unless withAgents is set. Agents that are
	// also in another scenario are always kept.
	DeleteScenario(ctx context.Context, id int64, withAgents bool) error
	// SetScenarioDisabled changes every agent in it and returns how many.
	SetScenarioDisabled(ctx context.Context, id int64, disabled bool) (int, error)
	// EnableScenarioSkipping turns on every agent in it that is off, without the
	// events that arrived meanwhile, and returns how many.
	EnableScenarioSkipping(ctx context.Context, id int64) (int, error)
	ExportScenario(ctx context.Context, id int64) (Export, error)
	// CheckImport changes nothing. It returns a *FormError on field "file" or
	// "url" if that is not a scenario.
	CheckImport(ctx context.Context, src ImportSource) (ImportReport, error)
	// ApplyImport returns ErrNotFound if the token has expired.
	ApplyImport(ctx context.Context, c ImportChoice) (ImportResult, error)
}

// ---- Credentials ----

// CredentialRow is a credential. There is no way to read its value.
type CredentialRow struct {
	Name    string
	Updated time.Time
	UsedBy  []Ref
	// Missing means that agents name it but it has no value yet.
	Missing bool
}

// Credentials lists and sets credentials.
type Credentials interface {
	// Credentials returns all by name, and those that agents name but that do
	// not exist.
	Credentials(ctx context.Context) ([]CredentialRow, error)
	SetCredential(ctx context.Context, name, value string) error
	DeleteCredential(ctx context.Context, name string) error
}

// ---- Settings ----

// MailSettings is the mail server.
type MailSettings struct {
	Host        string
	Port        int
	Security    string // "tls", "starttls" or "none"
	User        string
	HasPassword bool // the password itself is never sent to a page
	From        string
}

// SettingsView is the Settings screen.
type SettingsView struct {
	Mail             MailSettings
	Zone             string   // IANA name, "" for the server's own
	BaseURL          string   // public address, no slash at the end
	AllowedAddresses []string // private networks that agents may reach
	KeepRuns         time.Duration
	KeepEvents       time.Duration // for new agents, 0 is forever
	// Fixed holds the fields that a flag or environment variable sets, with its
	// name: {"zone": "GWAIHIR_ZONE"}. They are shown but cannot be edited.
	Fixed map[string]string
}

// SettingsForm is what the Settings screen sends.
type SettingsForm struct {
	SettingsView
	MailPassword string // "" keeps the old one
	DropPassword bool   // removes it
}

// Settings reads and changes the server's settings.
type Settings interface {
	Settings(ctx context.Context) (SettingsView, error)
	SaveSettings(ctx context.Context, f SettingsForm) error
	// SendTestMail uses the saved settings. A *UserError holds the mail
	// server's answer.
	SendTestMail(ctx context.Context, to string) error
	// Backup writes a consistent copy of the database. The key file is not in
	// it, and the screen says so.
	Backup(ctx context.Context, w io.Writer) error
}

// ---- Webhooks and feeds ----

// Public serves requests from outside, without a login.
type Public interface {
	// WebRequest runs an agent for a request to its address. user and agent are
	// Huginn's numbers from the address. It must return ErrNotFound alike for a
	// wrong secret, an unknown user or agent, a disabled agent and a type
	// without an address, and compare the secret in constant time.
	WebRequest(ctx context.Context, user, agent int64, r *agent.WebRequest) (*agent.WebResponse, error)
}
