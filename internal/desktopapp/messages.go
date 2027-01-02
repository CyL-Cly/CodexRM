package desktopapp

import (
	"encoding/json"
	"strconv"
	"strings"
)

func newMessage(id, role string, at int64, status string) message {
	return message{ID: id, Role: role, Status: status, CreatedAt: at, Attachments: []attachment{}, Items: []item{}}
}
func messageStatus(status string) string {
	switch status {
	case "failed", "error":
		return "error"
	case "interrupted", "cancelled":
		return "interrupted"
	case "inProgress", "active":
		return "streaming"
	default:
		return "done"
	}
}

const attachmentMarker = "[CodexRM attachment] "

func chatMessage(it rpcItem, at int64, status string) message {
	m := newMessage(it.ID, "assistant", at, status)
	if it.Type == "agentMessage" {
		m.Text = it.Text
		return m
	}
	m.Role, m.Status = "user", "done"
	var inputs []struct{ Type, Text, URL, Path string }
	_ = json.Unmarshal(it.Content, &inputs)
	var text []string
	for _, v := range inputs {
		switch v.Type {
		case "text":
			var a attachment
			if raw, found := strings.CutPrefix(v.Text, attachmentMarker); found && json.Unmarshal([]byte(raw), &a) == nil && a.Name != "" {
				m.Attachments = append(m.Attachments, a)
			} else {
				text = append(text, v.Text)
			}
		case "image", "localImage":
			mime, data, _ := strings.Cut(strings.TrimPrefix(v.URL, "data:"), ";base64,")
			m.Attachments = append(m.Attachments, attachment{Name: first(v.Path, "image"), MimeType: mime, DataBase64: data})
		}
	}
	m.Text = strings.Join(text, "\n")
	return m
}

// A file-change RPC may represent several independently selectable files.
// Keep the original ID on the first card so it absorbs any earlier deltas.
func activities(raw rpcItem, done bool) []item {
	if raw.Type != "fileChange" || len(raw.Changes) < 2 {
		return []item{activity(raw, done)}
	}
	items := make([]item, 0, len(raw.Changes))
	for i, change := range raw.Changes {
		part := raw
		part.Path, part.Changes = change.Path, raw.Changes[i:i+1]
		if i > 0 {
			part.ID += ":" + strconv.Itoa(i)
		}
		items = append(items, activity(part, done))
	}
	return items
}

func activity(raw rpcItem, done bool) item {
	it := item{ID: raw.ID, Title: raw.Type, Kind: "tool", Status: "running", DurationMs: raw.DurationMs, ExitCode: raw.ExitCode, Path: raw.Path, HTML: raw.HTML}
	if done {
		it.Status = "done"
	}
	if raw.Status == "failed" || raw.Status == "declined" || (raw.ExitCode != nil && *raw.ExitCode != 0) {
		it.Status = "failed"
	}
	switch raw.Type {
	case "commandExecution":
		it.Kind, it.Title, it.Command, it.Output = "command", first(raw.Command, "Command"), raw.Command, raw.AggregatedOutput
	case "fileChange":
		it.Kind = "file_change"
		for _, change := range raw.Changes {
			it.Path = first(it.Path, change.Path)
			it.Diff += change.Diff + "\n"
			added, removed := lineCounts(change.Diff)
			it.Additions += added
			it.Deletions += removed
		}
		it.Title = first(it.Path, "File changes")
	case "reasoning":
		var text []string
		_ = json.Unmarshal(raw.Content, &text)
		it.Kind, it.Title, it.Output = "reasoning", "Reasoning", first(strings.Join(raw.Summary, "\n"), strings.Join(text, "\n"), raw.Text)
	case "plan":
		it.Kind, it.Title, it.Output = "plan", "Plan", raw.Text
	case "visualization", "inlineVisualization":
		it.Kind, it.Title = "visualization", "Visualization"
	default:
		it.Title = first(raw.Tool, raw.Type)
		it.Output = first(raw.Text, raw.AggregatedOutput)
	}
	return it
}

func history(turns []rpcTurn, t thread) []message {
	messages := []message{}
	for _, turn := range turns {
		at := millis(turn.StartedAt)
		if at == 0 {
			at = t.CreatedAt
		}
		status := messageStatus(turn.Status)
		var pending []item
		lastReply := -1
		for _, it := range turn.Items {
			switch it.Type {
			case "userMessage":
				messages = append(messages, chatMessage(it, at, "done"))
			case "agentMessage":
				if lastReply >= 0 && status == "streaming" {
					messages[lastReply].Status = "done"
				}
				m := chatMessage(it, at, status)
				m.Items = append(m.Items, pending...)
				pending = nil
				lastReply = len(messages)
				messages = append(messages, m)
			default:
				pending = append(pending, activities(it, status != "streaming" || it.Status == "completed")...)
			}
		}
		if status == "streaming" {
			// Use the same temporary IDs as streamed activity cards. The first
			// reply will absorb them. A turn ID is never a future message ID.
			for _, it := range pending {
				m := newMessage("item-"+it.ID, "assistant", at, status)
				m.Items = append(m.Items, it)
				messages = append(messages, m)
			}
			continue
		}
		if len(pending) > 0 || lastReply == -1 && (turn.Error != nil || status != "done") {
			m := newMessage(turn.ID, "assistant", at, status)
			m.Items = append(m.Items, pending...)
			if turn.Error != nil {
				m.Text = turn.Error.Message
			}
			messages = append(messages, m)
		} else if turn.Error != nil && lastReply >= 0 && messages[lastReply].Text == "" {
			messages[lastReply].Text = turn.Error.Message
		}
	}
	return messages
}

func changesSummary(messages []message) object {
	count, added, removed := 0, 0, 0
	paths := make(map[string]bool)
	for _, m := range messages {
		for _, it := range m.Items {
			if it.Kind == "file_change" {
				if it.Path != "" && !paths[it.Path] {
					count++
					paths[it.Path] = true
				}
				added += it.Additions
				removed += it.Deletions
			}
		}
	}
	return object{"files": count, "additions": added, "deletions": removed}
}
