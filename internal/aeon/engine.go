package aeon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"

	"github.com/google/uuid"
)

type object = map[string]any

const maxChains = 256
const maxCalls = 128

type chainKey struct {
	Scope
	model, id string
}
type chain struct {
	thread, turn       string
	toolHash, baseHash [sha256.Size]byte
	expires            time.Time // zero while exclusively held by Run
	names              map[string]bool
	pending            map[string]string // opaque public call ID -> native request ID
	answered           map[string]bool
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
	toolsJSON, err := json.Marshal(r.Tools)
	if err != nil {
		return nil, invalid()
	}
	toolHash, baseHash := sha256.Sum256(toolsJSON), sha256.Sum256([]byte(r.Instructions))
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
	if r.PreviousID != "" || len(r.Results) > 0 {
		if c == nil || c.expires.IsZero() || len(r.Results) != len(c.pending) {
			return nil, invalid()
		}
		if r.Tools != nil && c.toolHash != toolHash || r.Instructions != "" && c.baseHash != baseHash {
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
		c = &chain{names: map[string]bool{}, toolHash: toolHash, baseHash: baseHash}
		for _, t := range r.Tools {
			if !validID(t.Name) || c.names[t.Name] || !json.Valid(t.Schema) {
				return nil, invalid()
			}
			c.names[t.Name] = true
		}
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
	c.expires = time.Time{}
	e.chains[k] = c
	return c, nil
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
	if c.thread == "" {
		p := object{"ephemeral": true, "threadSource": "aeon_child", "deferredEnvironment": true, "enableTokenUsageProjection": true, "model": r.Model, "config": object{"features": object{"flags": object{"apps": false}}}}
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
			for _, t := range r.Tools {
				spec = append(spec, object{"function": object{"name": t.Name, "description": t.Description, "inputSchema": t.Schema}})
			}
			p["dynamicTools"] = object{"values": spec}
		}
		var out struct{ Thread struct{ ID string } }
		if err = rpc.Unary(ctx, Thread+"Prewarm", p, &out); err != nil {
			return err
		}
		if !validID(out.Thread.ID) {
			return protocol()
		}
		c.thread = out.Thread.ID
	} else if len(r.Results) == 0 {
		if err = rpc.Unary(ctx, Thread+"Resume", object{"threadId": c.thread, "wait": true, "sharedAccess": false}, nil); err != nil {
			return err
		}
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	body, err := rpc.Attach(streamCtx, c.thread)
	if err != nil {
		return err
	}
	closeBody := sync.OnceFunc(func() { body.Close() })
	defer closeBody()
	if len(r.Results) > 0 {
		for _, res := range r.Results {
			id := c.pending[res.ID]
			p := object{"threadId": c.thread, "requestId": id, "result": object{"dynamicToolCallResponse": object{"success": !res.Failed, "contentItems": object{"values": []object{{"inputText": object{"text": res.Text}}}}}}}
			if err = rpc.Unary(ctx, Thread+"RespondServerRequest", p, nil); err != nil {
				return err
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
			p["summary"] = object{"string": "REASONING_SUMMARY_STRING_AUTO"}
		}
		if r.ServiceTier != "" {
			p["serviceTier"] = object{"string": r.ServiceTier}
		}
		var out struct {
			Turn             struct{ ID string }
			AdmissionOutcome string
		}
		if err = rpc.Unary(ctx, Thread+"AddUserMessage", p, &out); err != nil {
			return err
		}
		if !validID(out.Turn.ID) || out.AdmissionOutcome != "" && out.AdmissionOutcome != "ADD_USER_MESSAGE_RESPONSE_ADMISSION_OUTCOME_STARTED" {
			return protocol()
		}
		c.turn = out.Turn.ID
		c.answered = map[string]bool{}
	}
	c.pending = map[string]string{}
	if err = emit(Event{Kind: "start"}); err != nil {
		return err
	}
	if err = pumpTurn(streamCtx, cancel, body, closeBody, c, emit); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	c.expires = time.Now().Add(30 * time.Minute)
	e.mu.Unlock()
	return emit(Event{Kind: "done"})
}
