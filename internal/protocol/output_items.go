package protocol

func (it *replyItem) part(full bool) fields {
	s := ""
	if full {
		s = it.text.String()
	}
	if it.kind == "summary" {
		return fields{"type": "summary_text", "text": s}
	}
	return fields{"type": "output_text", "text": s, "annotations": []any{}}
}

func (it *replyItem) responseItem(full bool) fields {
	status := "in_progress"
	if full {
		status = "completed"
	}
	v := fields{"id": it.id, "status": status}
	parts := []fields{}
	if it.kind != "tool" && full {
		parts = append(parts, it.part(true))
	}
	switch it.kind {
	case "text":
		v["type"] = "message"
		v["role"] = "assistant"
		v["content"] = parts
	case "summary":
		v["type"] = "reasoning"
		v["summary"] = parts
	case "tool":
		v["type"] = "function_call"
		v["call_id"] = it.call.ID
		v["name"] = it.call.Name
		v["arguments"] = ""
		if full {
			v["arguments"] = it.call.Arguments
		}
	}
	return v
}

func (r *Reply) response(full bool) fields {
	output := make([]fields, 0, len(r.items))
	v := fields{"id": r.id, "object": "response", "created_at": r.created, "model": r.model, "status": "in_progress", "usage": nil, "error": nil, "incomplete_details": nil}
	if full {
		for _, it := range r.items {
			output = append(output, it.responseItem(true))
		}
		v["status"] = "completed"
		if r.hasUsage {
			v["usage"] = r.usageFields()
		}
	}
	v["output"] = output
	return v
}

type replyEmit func(string, fields)

func (r *Reply) itemFields(i int) fields {
	it := r.items[i]
	v := fields{"output_index": i, "item_id": it.id}
	switch it.kind {
	case "summary":
		v["summary_index"] = 0
	case "text":
		v["content_index"] = 0
	}
	return v
}

func (r *Reply) openItem(i int, emit replyEmit) {
	it := r.items[i]
	switch r.format {
	case "openai-response":
		emit("response.output_item.added", fields{"output_index": i, "item": it.responseItem(false)})
		if it.kind != "tool" {
			v := r.itemFields(i)
			v["part"] = it.part(false)
			emit(partEvent(it.kind)+".added", v)
		}
	case "claude":
		emit("content_block_start", fields{"index": i, "content_block": it.claudeBlock(false)})
	}
}

func partEvent(kind string) string {
	if kind == "summary" {
		return "response.reasoning_summary_part"
	}
	return "response.content_part"
}
func deltaEvent(kind string) string {
	switch kind {
	case "summary":
		return "response.reasoning_summary_text"
	case "tool":
		return "response.function_call_arguments"
	default:
		return "response.output_text"
	}
}

func (r *Reply) delta(i int, s string, emit replyEmit) {
	it := r.items[i]
	switch r.format {
	case "openai-response":
		v := r.itemFields(i)
		if it.kind == "tool" {
			s = it.call.Arguments
		}
		v["delta"] = s
		emit(deltaEvent(it.kind)+".delta", v)
	case "openai":
		d := fields{}
		switch it.kind {
		case "text":
			d["content"] = s
		case "summary":
			d["reasoning_content"] = s
		case "tool":
			c := chatCall(it.call)
			c["index"] = r.tools
			d["tool_calls"] = []fields{c}
		}
		emit("", r.chatChunk(d, nil))
	case "claude":
		var d fields
		switch it.kind {
		case "text":
			d = fields{"type": "text_delta", "text": s}
		case "summary":
			d = fields{"type": "thinking_delta", "thinking": s}
		case "tool":
			d = fields{"type": "input_json_delta", "partial_json": it.call.Arguments}
		}
		emit("content_block_delta", fields{"index": i, "delta": d})
	}
}
func (r *Reply) closeItem(i int, emit replyEmit) {
	it := r.items[i]
	switch r.format {
	case "openai-response":
		v := r.itemFields(i)
		if it.kind == "tool" {
			v["arguments"] = it.call.Arguments
			v["name"] = it.call.Name
		} else {
			v["text"] = it.text.String()
		}
		emit(deltaEvent(it.kind)+".done", v)
		if it.kind != "tool" {
			v = r.itemFields(i)
			v["part"] = it.part(true)
			emit(partEvent(it.kind)+".done", v)
		}
		emit("response.output_item.done", fields{"output_index": i, "item": it.responseItem(true)})
	case "claude":
		emit("content_block_stop", fields{"index": i})
	}
}
