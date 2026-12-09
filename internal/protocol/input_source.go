package protocol

// Explicit source format is preferred. Plain text messages share the same
// grammar; recognize Claude-only envelopes and block types when only the
// executor wire format is available.
func sourceDialect(o object) string {
	for _, k := range []string{"system", "thinking", "output_config"} {
		if _, ok := o[k]; ok {
			return "claude"
		}
	}
	if _, ok := o["tool_choice"].(object); ok {
		return "claude"
	}
	if tools, ok := o["tools"].([]any); ok && len(tools) > 0 && obj(tools[0])["input_schema"] != nil {
		return "claude"
	}
	for _, m := range arr(o["messages"]) {
		if blocks, ok := obj(m)["content"].([]any); ok {
			for _, b := range blocks {
				if one(opt(obj(b), "type"), "thinking tool_result tool_use") {
					return "claude"
				}
			}
		}
	}
	return "openai"
}

// Reject semantics that a host translation could discard. No text, tool
// definition or setting from this document is used to build the request.
func validateSource(format string, o object) map[string]bool {
	common := "model tools tool_choice stream metadata service_tier messages "
	_ = opt(o, "model")
	if v, ok := o["stream"]; ok {
		flag(v)
	}
	if v, ok := o["metadata"]; ok {
		for _, value := range obj(v) {
			str(value)
		}
	}
	if v, ok := o["service_tier"]; ok {
		require(one(str(v), "auto standard standard_only default fast priority ultrafast flex"))
	}
	claude := format == "claude"
	if claude {
		allowedFields(o, common+"system thinking output_config max_tokens")
		if v, ok := o["max_tokens"]; ok {
			require(integer(v) > 0)
		} // Required Claude hint; Aeon cannot enforce a hard cap.
		if v, ok := o["system"]; ok {
			content(v, "text")
		}
		if v, ok := o["output_config"]; ok {
			allowedFields(obj(v), "effort")
			str(obj(v)["effort"])
		}
		if v, ok := o["thinking"]; ok {
			x := obj(v)
			switch x["type"] {
			case "enabled":
				allowedFields(x, "type budget_tokens")
				require(integer(x["budget_tokens"]) > 0)
			case "disabled", "adaptive":
				allowedFields(x, "type")
			default:
				require(false)
			}
		}
	} else {
		require(format == "openai")
		allowedFields(o, common+"reasoning_effort response_format n stream_options store parallel_tool_calls prompt_cache_key")
		if v := o["prompt_cache_key"]; v != nil {
			require(len(str(v)) <= 256)
		}
		if v, ok := o["n"]; ok {
			require(integer(v) == 1)
		}
		if v, ok := o["response_format"]; ok {
			plainFormat(v)
		}
		if v, ok := o["store"]; ok {
			require(!flag(v))
		}
		if v, ok := o["parallel_tool_calls"]; ok {
			require(flag(v))
		}
		if v, ok := o["stream_options"]; ok {
			x := obj(v)
			allowedFields(x, "include_usage")
			if y, ok := x["include_usage"]; ok {
				flag(y)
			}
		}
	}
	if v, ok := o["tool_choice"]; ok {
		if claude {
			x := obj(v)
			allowedFields(x, "type")
			v = x["type"]
		}
		require(v == "auto")
	}
	if v := o["tools"]; v != nil {
		parseTools(format, arr(v))
	}
	results := map[string]bool{}
	record := func(raw any, failed bool) {
		id := identifier(raw)
		_, dup := results[id]
		require(!dup)
		results[id] = failed
	}
	for _, v := range arr(o["messages"]) {
		m := obj(v)
		role := str(m["role"])
		if !claude {
			switch role {
			case "tool":
				allowedFields(m, "role tool_call_id content")
				record(m["tool_call_id"], false)
			case "assistant":
				allowedFields(m, "role content tool_calls reasoning_content")
				_ = opt(m, "reasoning_content")
				if calls := m["tool_calls"]; calls != nil {
					for _, v := range arr(calls) {
						c := obj(v)
						allowedFields(c, "id type function")
						identifier(c["id"])
						require(c["type"] == "function")
						f := obj(c["function"])
						allowedFields(f, "name arguments")
						name(f["name"])
						obj(decode([]byte(str(f["arguments"]))))
					}
				}
			case "user", "system", "developer":
				allowedFields(m, "role content")
			default:
				require(false)
			}
			if m["content"] != nil {
				content(m["content"], "text")
			} else {
				require(role == "assistant" && len(arr(m["tool_calls"])) > 0)
			}
			continue
		}
		allowedFields(m, "role content")
		require(one(role, "assistant user"))
		if _, ok := m["content"].(string); ok {
			continue
		}
		blocks := arr(m["content"])
		require(len(blocks) > 0)
		n := 0
		for _, v := range blocks {
			b := obj(v)
			switch b["type"] {
			case "text":
				allowedFields(b, "type text")
				str(b["text"])
			case "thinking":
				require(role == "assistant")
				allowedFields(b, "type thinking signature")
				str(b["thinking"])
				require(opt(b, "signature") == "")
			case "tool_use":
				require(role == "assistant")
				allowedFields(b, "type id name input")
				identifier(b["id"])
				name(b["name"])
				obj(b["input"])
			case "tool_result":
				require(role == "user")
				allowedFields(b, "type tool_use_id content is_error")
				failed := false
				if x, ok := b["is_error"]; ok {
					failed = flag(x)
				}
				record(b["tool_use_id"], failed)
				if x, ok := b["content"]; ok {
					content(x, "text")
				}
				n++
			default:
				require(false)
			}
		}
		require(n == 0 || n == len(blocks))
	}
	return results
}
