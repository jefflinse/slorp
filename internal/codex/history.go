package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// historyPages bounds how many pages of turns one history call reads.
const historyPages = 50

// Exchanges returns what was said in a session, oldest first and at most
// limit of it: one exchange per turn, its first prompt and its final answer.
// A prompt that joined a running turn is part of that turn's exchange.
func (a *Adapter) Exchanges(ctx context.Context, id string, limit int) ([]hub.Exchange, error) {
	if !threadID.MatchString(id) {
		return nil, errors.New("codex: invalid session id")
	}
	var out []hub.Exchange
	var cursor string
	for page := 0; len(out) < limit && page < historyPages; page++ {
		p, err := a.turns(ctx, id, cursor, min(limit-len(out), 20))
		if notYet(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, t := range p.Data {
			x, ok := exchange(t)
			if !ok {
				if c := a.compaction(ctx, id, t); c != nil && len(out) > 0 {
					out = append(out, hub.Exchange{At: c.At, Compacted: c})
				}
				continue
			}
			out = append(out, x)
		}
		if p.NextCursor == nil || *p.NextCursor == "" || len(p.Data) == 0 {
			break
		}
		cursor = *p.NextCursor
	}
	slices.Reverse(out)
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (a *Adapter) turns(ctx context.Context, id, cursor string, limit int) (turnsPage, error) {
	params := map[string]any{"threadId": id, "itemsView": "summary", "sortDirection": "desc", "limit": max(1, limit)}
	if cursor != "" {
		params["cursor"] = cursor
	}
	var p turnsPage
	err := a.ask(ctx, "thread/turns/list", params, func(raw json.RawMessage) error { return json.Unmarshal(raw, &p) })
	return p, err
}

// exchange is what one turn in the summary view says; a turn with no items,
// such as a compaction, is none.
func exchange(t turn) (hub.Exchange, bool) {
	var x hub.Exchange
	for _, it := range t.Items {
		switch it.Type {
		case itemUser:
			if x.Prompt == "" {
				x.Prompt, x.At = it.text(), unixMilli(it.StartedAtMs)
			}
		case itemAgent:
			if str(it.Phase) == phaseFinal || x.Reply == "" {
				x.Reply = hub.Tail(it.Text, hub.ReplyLimit)
			}
		}
	}
	if x.At.IsZero() {
		x.At = unixSeconds(t.StartedAt)
	}
	return x, x.Prompt != "" || x.Reply != ""
}

// compaction reads the marker of a turn that has no items in the summary
// view, nil when it made none.
func (a *Adapter) compaction(ctx context.Context, id string, t turn) *hub.Compaction {
	var p itemsPage
	err := a.ask(ctx, "thread/items/list", map[string]any{"threadId": id, "turnId": t.ID, "limit": 5}, func(raw json.RawMessage) error { return json.Unmarshal(raw, &p) })
	if err != nil {
		return nil
	}
	for _, e := range p.Data {
		if e.Item.Type == itemCompaction {
			at := unixMilli(e.Item.StartedAtMs)
			if at.IsZero() {
				at = unixSeconds(t.StartedAt)
			}
			return &hub.Compaction{ID: e.Item.ID, At: at}
		}
	}
	return nil
}

// Reply returns in full the latest message Codex wrote in a session that
// ends with ends, empty when none does.
func (a *Adapter) Reply(ctx context.Context, id, ends string) (string, error) {
	if !threadID.MatchString(id) {
		return "", errors.New("codex: invalid session id")
	}
	ends = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ends), "…"))
	var cursor string
	for page := 0; page < historyPages; page++ {
		params := map[string]any{"threadId": id, "itemsView": "full", "sortDirection": "desc", "limit": 1}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var p turnsPage
		err := a.ask(ctx, "thread/turns/list", params, func(raw json.RawMessage) error { return json.Unmarshal(raw, &p) })
		if notYet(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		for _, t := range p.Data {
			for _, it := range slices.Backward(t.Items) {
				if it.Type == itemAgent && strings.HasSuffix(strings.TrimSpace(it.Text), ends) {
					return it.Text, nil
				}
			}
		}
		if p.NextCursor == nil || *p.NextCursor == "" || len(p.Data) == 0 {
			break
		}
		cursor = *p.NextCursor
	}
	return "", nil
}

// stdio makes one call to a Codex app server of its own on stdio, which it
// starts and ends.
func stdio(ctx context.Context, bin, home, method string, params any, read func(json.RawMessage) error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app-server")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting Codex: %w", err)
	}
	defer func() {
		in.Close()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		_ = cmd.Wait()
	}()
	enc := json.NewEncoder(in)
	send := func(v any) error { return enc.Encode(v) }
	info := map[string]any{"name": clientName, "title": "Slorp", "version": "history"}
	if err := send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": info, "capabilities": map[string]any{}}}); err != nil {
		return err
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 1<<20), messageLimit)
	for lines.Scan() {
		var m message
		if json.Unmarshal(lines.Bytes(), &m) != nil || !m.isResponse() {
			continue
		}
		id, _ := m.callID()
		if m.Error != nil {
			return m.Error
		}
		switch id {
		case 1:
			if err := send(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
				return err
			}
			if err := send(map[string]any{"id": 2, "method": method, "params": params}); err != nil {
				return err
			}
		case 2:
			return read(m.Result)
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("Codex ended without answering: %s", head(stderr.String(), 300))
}
