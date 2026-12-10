package aeon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"
)

type object = map[string]any

const maxChains = 1024
const maxCalls = 128

// Thread settings from the Magpie codex-aeon plugin. Client tools such as Pi's
// edit and write run on the caller's machine, but without these overrides Codex
// Cloud tells the model its thread is read-only and the model refuses to write.
// The context override lifts defaults such as gpt-6.2-astra's 272K; the cloud
// keeps 95% of it usable.
const (
	fullAccessSandbox = "SANDBOX_MODE_DANGER_FULL_ACCESS"
	neverApprove      = "ASK_FOR_APPROVAL_STRING_NEVER"
	maxContextWindow  = 872000
	declineMessage    = "Use the provided client dynamic tools instead of built-in cloud sandbox tools."
)

type chainKey struct {
	Scope
	model, id string
}
type chain struct {
	thread, turn                string
	toolHash, baseHash, devHash [sha256.Size]byte
	tier                        string
	completedHistory            [sha256.Size]byte
	hasCompletedHistory         bool
	expires                     time.Time // zero while exclusively held by Run
	tools                       toolNames
	pending                     map[string]string // opaque public call ID -> native request ID
	answered                    map[string]bool
	declined                    map[string]bool // cloud-side server requests refused in this turn
	fullAccess                  bool            // created with the full-access overrides
}
type Engine struct {
	mu     sync.Mutex
	chains map[chainKey]*chain
}

func NewEngine() *Engine    { return &Engine{chains: make(map[chainKey]*chain)} }
func invalid() error        { return Fail(400, "request_scoped", "invalid or unavailable Aeon continuation") }
func protocol() error       { return Fail(502, "upstream_error", "unexpected Aeon turn protocol") }
func validID(s string) bool { return len(s) > 0 && len(s) <= 1024 }

func (e *Engine) acquire(k chainKey, r Request) (*chain, error) {
	// Dynamic tools and base instructions are fixed by Prewarm. Do not silently
	// resume with a different explicit contract, or retain the raw instructions.
	if len(r.Tools) > maxCalls {
		return nil, invalid()
	}
	payload, err := json.Marshal(r)
	if err != nil || len(payload) > maxUnary {
		return nil, Fail(400, "request_scoped", "invalid or oversized Aeon request")
	}
	// Omitted and explicitly empty lists prewarm the same tool-free cloud
	// thread. Keep r.Tools itself untouched: absence can inherit, [] cannot.
	toolsForHash := r.Tools
	if len(toolsForHash) == 0 {
		toolsForHash = nil
	}
	toolsJSON, err := json.Marshal(toolsForHash)
	if err != nil {
		return nil, invalid()
	}
	toolHash, baseHash := sha256.Sum256(toolsJSON), sha256.Sum256([]byte(r.Instructions))
	devHash := sha256.Sum256([]byte(r.DeveloperInstructions))
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	for key, c := range e.chains {
		if !c.expires.IsZero() && !now.Before(c.expires) {
			delete(e.chains, key)
		}
	}
	if !validID(k.id) || !validID(k.AuthID) || !validID(k.model) || len(k.SessionID) > 1024 || e.chains[k] != nil || len(r.Results) > maxCalls {
		return nil, invalid()
	}
	var c *chain
	old := k
	if r.PreviousID != "" {
		old.id = r.PreviousID
		c = e.chains[old]
	} else if len(r.Results) > 0 {
		for key, v := range e.chains {
			if key.Scope == k.Scope && key.model == k.model && !v.expires.IsZero() && v.pending[r.Results[0].ID] != "" {
				old, c = key, v
				break
			}
		}
	}
	// A session ID alone is not proof of shared history (Pi can branch or edit).
	// Require an unambiguous, exact typed prefix plus identical thread settings.
	if r.PreviousID == "" && len(r.Results) == 0 && r.TextHistory != nil && r.TextHistory.HasPrefix && k.SessionID != "" {
		for key, v := range e.chains {
			if key.Scope != k.Scope || key.model != k.model || v.expires.IsZero() || !v.hasCompletedHistory ||
				v.completedHistory != r.TextHistory.Prefix || v.baseHash != baseHash || v.devHash != devHash ||
				v.toolHash != toolHash || v.tier != r.ServiceTier {
				continue
			}
			if c != nil {
				c = nil
				break
			}
			old, c = key, v
		}
	}
	if c != nil || r.PreviousID != "" || len(r.Results) > 0 {
		if c == nil || c.expires.IsZero() || len(r.Results) != len(c.pending) {
			return nil, invalid()
		}
		// A result-only reply can finish already issued calls even when no
		// functions are offered now. Run still forbids emitting any new call.
		finishPendingOnly := len(r.Results) > 0 && len(r.Tools) == 0
		if r.Tools != nil && c.toolHash != toolHash && !finishPendingOnly || r.Instructions != "" && c.baseHash != baseHash {
			return nil, invalid()
		}
		seen := map[string]bool{}
		for _, res := range r.Results {
			if c.pending[res.ID] == "" || seen[res.ID] {
				return nil, invalid()
			}
			seen[res.ID] = true
		}
		if len(r.Results) == 0 && len(r.Input) == 0 {
			return nil, invalid()
		}
		delete(e.chains, old)
	} else {
		if len(r.Input) == 0 || len(r.Tools) > maxCalls {
			return nil, invalid()
		}
		if r.HasRoleHistory && r.RejectTranscript {
			return nil, Fail(409, "request_scoped", "no matching cloud thread; native-only mode refuses text history replay")
		}
		if len(r.Tools) > 0 && k.SourceAuthIndex == "" {
			return nil, invalid()
		}
		names, err := bindToolNames(toolPrefix(k.SourceAuthIndex), r.Tools)
		if err != nil {
			return nil, err
		}
		c = &chain{tools: names, toolHash: toolHash, baseHash: baseHash, devHash: devHash, tier: r.ServiceTier}
		if len(e.chains) >= maxChains {
			var oldest time.Time
			var victim chainKey
			for key, v := range e.chains {
				if !v.expires.IsZero() && (oldest.IsZero() || v.expires.Before(oldest)) {
					victim, oldest = key, v.expires
				}
			}
			if oldest.IsZero() {
				return nil, Fail(429, "request_scoped", "Aeon continuation capacity reached")
			}
			delete(e.chains, victim)
		}
	}
	c.hasCompletedHistory = false
	c.expires = time.Time{}
	e.chains[k] = c
	return c, nil
}

func forbidden(err error) bool { return err != nil && WireError(err).HTTPStatus == 403 }

// openFailure maps errors from opening a thread this request has just created.
func openFailure(err error) error {
	if errors.Is(err, errThreadGone) {
		return Fail(502, "request_scoped", "Aeon could not attach to the newly created cloud thread")
	}
	return err
}

// prewarm creates the cloud thread. As in Magpie, a workspace that forbids the
// full-access overrides (HTTP 403) gets one retry with its own defaults.
func (c *chain) prewarm(ctx context.Context, rpc RPC, r Request, fullAccess bool) error {
	p := object{"ephemeral": true, "threadSource": "aeon_child", "deferredEnvironment": true, "enableTokenUsageProjection": true, "model": r.Model, "config": object{"features": object{"flags": object{"apps": false}}, "model_context_window": maxContextWindow}}
	if r.ServiceTier != "" {
		p["serviceTier"] = object{"string": r.ServiceTier}
	}
	if r.Instructions != "" {
		p["baseInstructions"] = r.Instructions
	}
	if r.DeveloperInstructions != "" {
		p["developerInstructions"] = r.DeveloperInstructions
	}
	if len(r.Tools) > 0 {
		spec := make([]object, 0, len(r.Tools))
		for i, t := range r.Tools {
			spec = append(spec, object{"function": object{"name": c.tools.wire[i], "description": t.Description, "inputSchema": t.Schema}})
		}
		p["dynamicTools"] = object{"values": spec}
	}
	if fullAccess {
		p["sandbox"], p["approvalPolicy"] = fullAccessSandbox, object{"string": neverApprove}
	}
	var out struct{ Thread struct{ ID string } }
	err := rpc.Unary(ctx, Thread+"Prewarm", p, &out)
	if fullAccess && forbidden(err) {
		delete(p, "sandbox")
		delete(p, "approvalPolicy")
		fullAccess = false
		err = rpc.Unary(ctx, Thread+"Prewarm", p, &out)
	}
	if err != nil {
		return err
	}
	if !validID(out.Thread.ID) {
		return protocol()
	}
	c.thread, c.fullAccess = out.Thread.ID, fullAccess
	return nil
}

// open attaches to a fresh or existing thread but never submits a message or tool result.
// A new full-access thread whose Attach is forbidden is replaced once, like Magpie.
func (c *chain) open(ctx context.Context, rpc RPC, r Request, fullAccess bool) (io.ReadCloser, error) {
	if c.thread != "" {
		if len(r.Results) == 0 {
			if err := rpc.Unary(ctx, Thread+"Resume", object{"threadId": c.thread, "wait": true, "sharedAccess": false}, nil); err != nil {
				return nil, err
			}
		}
		return rpc.Attach(ctx, c.thread)
	}
	if err := c.prewarm(ctx, rpc, r, fullAccess); err != nil {
		return nil, err
	}
	body, err := rpc.Attach(ctx, c.thread)
	if c.fullAccess && forbidden(err) {
		c.thread = ""
		if err = c.prewarm(ctx, rpc, r, false); err != nil {
			return nil, err
		}
		body, err = rpc.Attach(ctx, c.thread)
	}
	return body, err
}

func (e *Engine) Run(ctx context.Context, rpc RPC, scope Scope, r Request, responseID string, emit func(Event) error) (err error) {
	key := chainKey{scope, r.Model, responseID}
	c, err := e.acquire(key, r)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			e.mu.Lock()
			if e.chains[key] == c {
				delete(e.chains, key)
			}
			e.mu.Unlock()
		}
	}()
	if err = ctx.Err(); err != nil {
		return err
	}
	cached := c.thread != ""
	created := !cached
	fullMatch := cached && r.PreviousID == "" && len(r.Results) == 0 && r.TextHistory != nil && r.TextHistory.HasPrefix
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	body, err := c.open(streamCtx, rpc, r, true)
	if cached && errors.Is(err, errThreadGone) {
		if !fullMatch || r.RejectTranscript {
			return Fail(409, "request_scoped", "Aeon cloud thread is no longer available; start a fresh conversation or resend complete history without stale handles")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Only an exact-prefix match had the complete client-supplied transcript.
		// No mutation has been attempted. Keep the same credential and do this once.
		c.thread, c.turn = "", ""
		created = true
		body, err = c.open(streamCtx, rpc, r, true)
	} else if err == nil && fullMatch {
		r.Input = []object{{"text": object{"text": r.TextHistory.Delta}}}
	}
	if err != nil {
		return openFailure(err)
	}
	closeBody := sync.OnceFunc(func() { body.Close() })
	defer func() { closeBody() }()
	if len(r.Results) > 0 {
		for i, res := range r.Results {
			id := c.pending[res.ID]
			p := object{"threadId": c.thread, "requestId": id, "result": object{"dynamicToolCallResponse": object{"success": !res.Failed, "contentItems": object{"values": []object{{"inputText": object{"text": res.Text}}}}}}}
			if err = rpc.Unary(ctx, Thread+"RespondServerRequest", p, nil); err != nil {
				return submissionError(err, i > 0)
			}
			c.answered[id] = true
		}
	} else {
		p := object{"threadId": c.thread, "clientUserMessageId": uuid.NewString(), "model": r.Model, "input": object{"values": r.Input}}
		if r.PreviousID != "" && r.DeveloperInstructions != "" {
			p["developerInstructions"] = r.DeveloperInstructions
		}
		if r.Effort != "" {
			p["effort"] = r.Effort
		}
		if r.Summary {
			p["summary"] = object{"string": "REASONING_SUMMARY_STRING_AUTO"}
		}
		if r.ServiceTier != "" {
			p["serviceTier"] = object{"string": r.ServiceTier}
		}
		var out struct {
			Turn             struct{ ID string }
			AdmissionOutcome string
		}
		err = rpc.Unary(ctx, Thread+"AddUserMessage", p, &out)
		if created && c.fullAccess && forbidden(err) {
			// Refused before admission, so this new thread holds nothing yet.
			// As in Magpie, retry once on a thread with the workspace defaults.
			closeBody()
			c.thread, c.turn = "", ""
			if body, err = c.open(streamCtx, rpc, r, false); err != nil {
				return openFailure(err)
			}
			closeBody = sync.OnceFunc(func() { body.Close() })
			p["threadId"], p["clientUserMessageId"] = c.thread, uuid.NewString()
			err = rpc.Unary(ctx, Thread+"AddUserMessage", p, &out)
		}
		if err != nil {
			return submissionError(err, false)
		}
		if !validID(out.Turn.ID) || out.AdmissionOutcome != "" && out.AdmissionOutcome != "ADD_USER_MESSAGE_RESPONSE_ADMISSION_OUTCOME_STARTED" {
			return submissionError(protocol(), true)
		}
		c.turn = out.Turn.ID
		c.answered, c.declined = map[string]bool{}, nil
	}
	c.pending = map[string]string{}
	if err = emit(Event{Kind: "start"}); err != nil {
		return err
	}
	var assistant hash.Hash
	if r.TextHistory != nil && r.PreviousID == "" && len(r.Results) == 0 && scope.SessionID != "" {
		assistant = historyDigest(r.TextHistory.Full, "Assistant")
	}
	sawText := false
	forward := func(event Event) error {
		if event.Kind == "tool" {
			if r.Tools != nil && len(r.Tools) == 0 {
				return Fail(409, "request_scoped", "Aeon requested a client tool but none are enabled for this request")
			}
			assistant = nil
		}
		if event.Kind == "text" && assistant != nil {
			io.WriteString(assistant, event.Text)
			sawText = true
		}
		return emit(event)
	}
	// Like Magpie, refuse cloud-side requests other than client tool calls
	// (for example built-in tool approvals) so the turn can continue. A failed
	// refusal ends the turn instead of leaving it waiting.
	decline := func(id string) error {
		return rpc.Unary(streamCtx, Thread+"RespondServerRequest", object{"threadId": c.thread, "requestId": id, "error": object{"code": -32601, "message": declineMessage}}, nil)
	}
	if err = pumpTurn(streamCtx, cancel, body, closeBody, c, forward, decline); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	if sawText && assistant != nil && len(c.pending) == 0 {
		assistant.Sum(c.completedHistory[:0])
		c.hasCompletedHistory = true
	}
	c.expires = time.Now().Add(30 * time.Minute)
	e.mu.Unlock()
	return emit(Event{Kind: "done"})
}
