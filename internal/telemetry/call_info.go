package telemetry

type CallInfo struct {
	TaskID  string `json:"task_id,omitempty" jsonschema:"Unique short name for this call"`
	ModelID string `json:"model_id,omitempty" jsonschema:"Actual LLM identifier if known"`
	From    string `json:"from,omitempty" jsonschema:"Client or site such as codex, claude code, chatgpt.com or gemini.google.com"`
	Descrip string `json:"descrip,omitempty" jsonschema:"One sentence explaining this call"`
}

func (h *Hub) ClientForCall(id string) ClientRecord {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if c := h.clients[id]; c != nil {
		return c.rec
	}
	return ClientRecord{}
}
