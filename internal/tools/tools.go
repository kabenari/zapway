// Package tools is what a skill may do (WI-68): built-in read-only tools, web
// tools that call one approved address, and tools of registered MCP servers.
//
// The rules, in one place:
//   - a skill run can call only the tools its approved SKILL.md lists, and of
//     the stored ones only those an administrator approved, as they were then;
//   - the model chooses arguments only, never an address or a credential;
//   - every call is admitted as the paying key's, checked against its schema
//     and passed through that key's guardrails;
//   - a tool credential is sent to its own address only, and removed from
//     whatever comes back. Nothing here logs arguments or results.
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/skills"
	"github.com/zapway/zapway/internal/store"
)

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ValidName reports whether a stored tool may be called name.
func ValidName(name string) bool {
	return nameRE.MatchString(name) && !slices.ContainsFunc(builtins, func(b builtin) bool { return b.name == name })
}

// MaxResult bounds what one call gives back to the model.
const MaxResult = 64 << 10

// Label binds a web tool's sealed credential to its row and address, so it can
// never be sent anywhere else.
func Label(id, address string) string { return "tool:" + id + ":" + address }

// Gateway is what tools need from the data plane. *dataplane.Gateway satisfies
// it.
type Gateway interface {
	BeginTool(keyID, metadata string) (*dataplane.ToolUse, error)
	KeyModels(keyID string) ([]dataplane.KeyModel, bool)
	KeyInfo(keyID string) (dataplane.KeyInfo, bool)
}

// MCP calls a tool of a registered server as a key, which must have been given
// that server. *mcp.Gateway satisfies it.
type MCP interface {
	Call(ctx context.Context, keyID, serverID, tool, metadata string, args json.RawMessage) (json.RawMessage, error)
}

// Config configures the catalogue. Store and Gateway are required.
type Config struct {
	Store   store.Store
	Cipher  *secrets.Cipher // nil: tools with a credential cannot run
	Gateway Gateway
	MCP     MCP             // nil: MCP tools cannot run
	Guard   *netguard.Guard // nil allows no private address
	Pricing *pricing.Catalog
	Logger  *slog.Logger
	Now     func() time.Time
}

// Catalog hands out the tools of a run.
type Catalog struct {
	c    Config
	http *http.Client
}

// New returns a Catalog.
func New(c Config) *Catalog {
	if c.Guard == nil {
		c.Guard = &netguard.Guard{}
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return &Catalog{c: c, http: &http.Client{
		Transport: c.Guard.Transport(10 * time.Second),
		// A redirect could carry the credential to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Scope is whose data a run's built-in tools may read: the paying key's, or
// with OrgWide (a run an administrator stands for) the organisation's.
type Scope struct {
	OrgID, KeyID string
	OrgWide      bool
}

// Spec is a tool as a model is told about it.
type Spec struct {
	Name, Description string
	Schema            json.RawMessage
}

// Result is what one call gives the model. Failed marks a refusal or an error,
// whose text says why.
type Result struct {
	Text   string
	Failed bool
}

func failed(format string, args ...any) Result {
	b, _ := json.Marshal(map[string]string{"error": fmt.Sprintf(format, args...)})
	return Result{Text: string(b), Failed: true}
}

type entry struct {
	spec   Spec
	schema *Schema
	stored *store.Tool // nil for a built-in
	run    func(ctx context.Context, args []byte) (any, error)
}

// Set is the tools of one run.
type Set struct {
	c       *Catalog
	scope   Scope
	entries []entry
	missing []string
}

// Open resolves the tools a skill lists. A listed name that is no built-in and
// no approved tool of the organisation is left out and reported by Missing.
// With builtinsOnly (an unapproved skill) no stored tool is given.
func (c *Catalog) Open(ctx context.Context, scope Scope, listed []string, builtinsOnly bool) (*Set, error) {
	s := &Set{c: c, scope: scope}
	var stored []store.Tool
	if !builtinsOnly {
		var err error
		if stored, err = c.c.Store.ListTools(ctx, scope.OrgID); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for _, name := range listed {
		if seen[name] {
			continue
		}
		seen[name] = true
		if name == skills.ComparisonTool {
			continue // run by the gateway, never offered to a model
		}
		if i := slices.IndexFunc(builtins, func(b builtin) bool { return b.name == name }); i >= 0 {
			b := builtins[i]
			schema, err := Compile([]byte(b.schema))
			if err != nil {
				return nil, err
			}
			s.entries = append(s.entries, entry{spec: Spec{Name: name, Description: b.description, Schema: json.RawMessage(b.schema)},
				schema: schema, run: func(ctx context.Context, args []byte) (any, error) { return b.run(ctx, c, scope, args) }})
			continue
		}
		i := slices.IndexFunc(stored, func(t store.Tool) bool { return t.Name == name && t.Status == store.ToolApproved })
		if i < 0 {
			s.missing = append(s.missing, name)
			continue
		}
		t := stored[i]
		schema, err := Compile([]byte(t.InputSchema))
		if err != nil {
			s.missing = append(s.missing, name)
			continue
		}
		s.entries = append(s.entries, entry{spec: Spec{Name: name, Description: t.Description, Schema: json.RawMessage(t.InputSchema)},
			schema: schema, stored: &t})
	}
	return s, nil
}

// Specs lists the tools the model is offered.
func (s *Set) Specs() []Spec {
	out := make([]Spec, len(s.entries))
	for i, e := range s.entries {
		out[i] = e.spec
	}
	return out
}

// Missing lists the names the skill lists and may not use.
func (s *Set) Missing() []string { return s.missing }

// Fingerprint changes when the tools offered change.
func (s *Set) Fingerprint() string {
	h := sha256.New()
	for _, e := range s.entries {
		h.Write([]byte(e.spec.Name))
		if e.stored != nil {
			h.Write([]byte(e.stored.ID + ":" + strconv.Itoa(e.stored.Revision)))
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// External reports whether any offered tool leaves the gateway, so that what it
// answers can change without anything here changing.
func (s *Set) External() bool {
	return slices.ContainsFunc(s.entries, func(e entry) bool { return e.stored != nil })
}

// Call runs a tool the model asked for. The only errors returned are the key's
// own refusals (dataplane.ErrTool*, dataplane.ErrKeyInactive) and ctx ending;
// everything else is a failed Result the model may read.
func (s *Set) Call(ctx context.Context, name string, args []byte) (Result, error) {
	i := slices.IndexFunc(s.entries, func(e entry) bool { return e.spec.Name == name })
	if i < 0 {
		return failed("this skill has no such tool"), nil
	}
	e := s.entries[i]
	if e.stored != nil {
		// Approval and definition as they are now, not as when the run began.
		t, err := s.c.c.Store.GetTool(ctx, e.stored.ID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && (t.Status != store.ToolApproved || t.Revision != e.stored.Revision)) {
			return failed("the tool is no longer approved"), nil
		} else if err != nil {
			return Result{}, err
		}
		e.stored = &t
	}
	if len(strings.TrimSpace(string(args))) == 0 {
		args = []byte("{}")
	}
	if len(args) > MaxResult {
		return failed("the arguments are too large"), nil
	}
	if v, err := decode(args); err != nil {
		return failed("the arguments are not JSON"), nil
	} else if _, object := v.(map[string]any); !object {
		return failed("the arguments must be an object"), nil
	}
	if e.stored != nil && e.stored.Kind == store.ToolMCP {
		return s.callMCP(ctx, e, args)
	}
	use, err := s.c.c.Gateway.BeginTool(s.scope.KeyID, "")
	if err != nil {
		return Result{}, err
	}
	defer use.Done()
	checked, err := use.Arguments(ctx, args)
	if err != nil {
		return blocked(err)
	}
	if err := e.schema.Check(checked); err != nil {
		return failed("%s", err.Error()), nil
	}
	var out any
	if e.stored == nil {
		out, err = e.run(ctx, checked)
	} else {
		out, err = s.c.callWeb(ctx, *e.stored, checked)
	}
	s.c.log(ctx, s.scope, name, err != nil)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		var told toolError
		if errors.As(err, &told) {
			return failed("%s", told.Error()), nil
		}
		s.c.c.Logger.ErrorContext(ctx, "skill tool failed", "tool", name, "error", err.Error())
		return failed("the tool could not be run"), nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return failed("the tool gave an unreadable answer"), nil
	}
	res, err := use.Result(ctx, b)
	if err != nil {
		return blocked(err)
	}
	return limit(res), nil
}

// callMCP goes through the MCP gateway, which admits the call, applies the
// guardrails and removes the server's credential.
func (s *Set) callMCP(ctx context.Context, e entry, args []byte) (Result, error) {
	if err := e.schema.Check(args); err != nil {
		return failed("%s", err.Error()), nil
	}
	if s.c.c.MCP == nil {
		return failed("MCP tools are not available"), nil
	}
	res, err := s.c.c.MCP.Call(ctx, s.scope.KeyID, e.stored.MCPServerID, e.stored.MCPTool, "", args)
	s.c.log(ctx, s.scope, e.spec.Name, err != nil)
	switch {
	case errors.Is(err, dataplane.ErrToolBlocked), errors.Is(err, dataplane.ErrToolRateLimited),
		errors.Is(err, dataplane.ErrToolPolicy), errors.Is(err, dataplane.ErrToolMetadata), errors.Is(err, dataplane.ErrKeyInactive):
		return blocked(err)
	case ctx.Err() != nil:
		return Result{}, ctx.Err()
	case err != nil:
		return failed("the key was not given the tool's MCP server, or the server does not offer it"), nil
	}
	out := limit(res)
	var head struct {
		IsError bool `json:"isError"`
	}
	out.Failed = json.Unmarshal(res, &head) == nil && head.IsError
	return out, nil
}

// blocked turns a guardrail block into a result and leaves the key's other
// refusals as errors, for the caller to wait on or stop.
func blocked(err error) (Result, error) {
	if errors.Is(err, dataplane.ErrToolBlocked) {
		return failed("a guardrail of the key blocked this call"), nil
	}
	return Result{}, err
}

func limit(b []byte) Result {
	if len(b) <= MaxResult {
		return Result{Text: string(b)}
	}
	return Result{Text: strings.ToValidUTF8(string(b[:MaxResult]), "") + " [cut off]"}
}

// log records names and ids only, never arguments or results.
func (c *Catalog) log(ctx context.Context, scope Scope, name string, failed bool) {
	c.c.Logger.InfoContext(ctx, "skill tool call", "key_id", scope.KeyID, "tool", name, "failed", failed)
}

// toolError is a failure whose text is the gateway's own and may be shown.
type toolError string

func (e toolError) Error() string { return string(e) }
