package session

import (
	"encoding/json"
	"regexp"
	"strings"
)

// citationMarker matches the private-use markers ChatGPT puts around source
// references (cite…); the web page turns them into links.
var citationMarker = regexp.MustCompile(`\x{E200}[^\x{E201}]*\x{E201}`)

type parsedTurn struct {
	exact        bool // Text is the complete reply as it was sent
	Text         string
	ImageURLs    []string
	AssetIDs     []string
	SandboxPaths []string
	MessageID    string
	HasImage     bool
}

func parseConversationSSE(raw string) parsedTurn {
	var turn parsedTurn
	var state sseState
	seenURL := map[string]bool{}
	seenAsset := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(data), &obj); err != nil {
			continue
		}
		state.apply(obj, &turn)
		if !state.user { // pictures the user sent are not generated ones
			scanImages(obj, &turn, seenURL, seenAsset)
		}
	}
	turn.Text = strings.TrimSpace(withoutWidgetTags(citationMarker.ReplaceAllString(turn.Text, "")))
	turn.SandboxPaths = uniqueStrings(append(turn.SandboxPaths, extractSandboxPaths(turn.Text)...))
	turn.HasImage = turn.HasImage || len(turn.ImageURLs) > 0 || len(turn.AssetIDs) > 0
	return turn
}

// sseState follows ChatGPT's delta stream. An event may leave out its path, in
// which case it continues the previous one, and one stream carries several
// messages (reasoning, tool calls, the answer).
type sseState struct {
	path       string
	hidden     bool     // current message is not part of the visible reply
	commentary bool     // current message is a progress note before the answer
	user       bool     // current message is the prompt
	sent       []string // files found in the prompt
	finished   bool     // current message is complete
	replace    bool     // a new visible message started; its first text replaces the old
}

func (st *sseState) apply(obj map[string]any, turn *parsedTurn) {
	if msg, _ := obj["message"].(map[string]any); msg != nil {
		st.message(msg, turn)
	}
	if p, ok := obj["p"].(string); ok {
		st.path = p
	}
	op, _ := obj["o"].(string)
	switch v := obj["v"].(type) {
	case string:
		st.chunk(st.path, op, v, turn)
	case map[string]any:
		if msg, _ := v["message"].(map[string]any); msg != nil {
			st.message(msg, turn)
		}
	case []any:
		for _, item := range v {
			patch, _ := item.(map[string]any)
			if patch == nil {
				continue
			}
			chunk, _ := patch["v"].(string)
			path, _ := patch["p"].(string)
			op, _ := patch["o"].(string)
			st.chunk(path, op, chunk, turn)
		}
	}
}

func (st *sseState) message(msg map[string]any, turn *parsedTurn) {
	author, _ := msg["author"].(map[string]any)
	role, _ := author["role"].(string)
	recipient, _ := msg["recipient"].(string)
	content, _ := msg["content"].(map[string]any)
	kind, _ := content["content_type"].(string)
	st.path = ""
	st.finished = false
	st.user = role == "user"
	if st.user {
		if raw, err := json.Marshal([]any{msg["content"], msg["metadata"]}); err == nil {
			st.sent = append(st.sent, fileKeys(string(raw))...)
		}
	}
	channel, _ := msg["channel"].(string)
	st.commentary = channel != "" && channel != "final"
	st.hidden = role != "assistant" || (recipient != "" && recipient != "all") ||
		(kind != "" && kind != "text" && kind != "multimodal_text")
	if role != "assistant" {
		return
	}
	if id, _ := msg["id"].(string); strings.TrimSpace(id) != "" {
		turn.MessageID = strings.TrimSpace(id)
	}
	parts := assistantParts(msg)
	turn.SandboxPaths = uniqueStrings(append(turn.SandboxPaths, extractSandboxPaths(parts)...))
	if st.hidden {
		return
	}
	st.replace = true
	if parts != "" {
		turn.Text = parts
		st.replace = false
	}
}

func (st *sseState) chunk(path, op, chunk string, turn *parsedTurn) {
	if chunk == "" {
		return
	}
	if path == "/message/status" && chunk == "finished_successfully" {
		st.finished = true
		return
	}
	turn.SandboxPaths = uniqueStrings(append(turn.SandboxPaths, extractSandboxPaths(chunk)...))
	if st.hidden || (path != "" && !strings.Contains(path, "content/parts")) {
		return
	}
	if op == "replace" || st.replace {
		turn.Text = chunk
	} else {
		turn.Text += chunk
	}
	st.replace = false
}

func assistantParts(msg map[string]any) string {
	content, _ := msg["content"].(map[string]any)
	parts, _ := content["parts"].([]any)
	if len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	for _, part := range parts {
		if s, ok := part.(string); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

func scanImages(v any, turn *parsedTurn, seenURL, seenAsset map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		ct, _ := x["content_type"].(string)
		if isImageContentType(ct) {
			turn.HasImage = true
		}
		if name, _ := x["name"].(string); isImageToolName(name) {
			turn.HasImage = true
		}
		if recipient, _ := x["recipient"].(string); isImageToolName(recipient) {
			turn.HasImage = true
		}
		if _, ok := x["image_gen"]; ok {
			turn.HasImage = true
		}
		if pointer, _ := x["asset_pointer"].(string); pointer != "" {
			id := fileIDFromPointer(pointer)
			if id != "" && !seenAsset[id] {
				seenAsset[id] = true
				turn.AssetIDs = append(turn.AssetIDs, id)
			}
			if isImageContentType(ct) || ct == "" {
				turn.HasImage = true
			}
		}
		for _, key := range []string{"url", "download_url", "downloadUrl", "src", "image_url"} {
			if u := stringValue(x[key]); isGeneratedImageURL(u) && !seenURL[u] {
				seenURL[u] = true
				turn.ImageURLs = append(turn.ImageURLs, u)
				turn.HasImage = true
			}
		}
		for _, child := range x {
			scanImages(child, turn, seenURL, seenAsset)
		}
	case []any:
		for _, item := range x {
			scanImages(item, turn, seenURL, seenAsset)
		}
	case string:
		if isGeneratedImageURL(x) && !seenURL[x] {
			seenURL[x] = true
			turn.ImageURLs = append(turn.ImageURLs, x)
			turn.HasImage = true
		}
		if strings.Contains(x, "sandbox:") {
			turn.SandboxPaths = uniqueStrings(append(turn.SandboxPaths, extractSandboxPaths(x)...))
		}
		if id := fileIDFromPointer(x); (strings.Contains(x, "file-service://") || strings.Contains(x, "sediment://")) && id != "" && !seenAsset[id] {
			seenAsset[id] = true
			turn.AssetIDs = append(turn.AssetIDs, id)
			turn.HasImage = true
		}
	}
}

func stringValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case map[string]any:
		if u, _ := t["url"].(string); u != "" {
			return u
		}
	}
	return ""
}

func isImageContentType(ct string) bool {
	return strings.Contains(strings.ToLower(ct), "image")
}

func isImageToolName(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "dalle") || strings.Contains(n, "image_gen") || strings.Contains(n, "t2i") || strings.Contains(n, "text2im")
}
