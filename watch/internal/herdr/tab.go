package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"
)

var errTabName = errors.New("could not name the Herdr tab")

// NameLaunchTab names a newly adopted tab without touching Core's terminal name
// or the agent's live title. Only the launching host may update its own session.
func NameLaunchTab(ctx context.Context, address, space, label, name string) error {
	path := os.Getenv("HC_TERMINAL_SOCKET")
	if path == "" || path != Endpoint() || os.Getenv("CENCI_SANDBOX") == "1" {
		return nil
	}
	if !ValidTerminalHint(address, TerminalScope(path)) || !ValidSpace(space) || label == "" || name == "" {
		return errTabName
	}
	const budget = 1500 * time.Millisecond
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	c, _ := dialCore(ctx, path, budget)
	if c == nil {
		return errTabName
	}
	defer c.close()

	// Desktop adopts a terminal asynchronously. Retry only until it appears,
	// or after a concurrent edit. Always start again from the latest version.
	for delay := 25 * time.Millisecond; ; delay = min(2*delay, 400*time.Millisecond) {
		retry, err := c.nameTab(address, space, label, name)
		if !retry {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (c *connection) nameTab(address, space, label, name string) (retry bool, err error) {
	var doc struct {
		Version uint64
		Value   json.RawMessage
	}
	if !c.call(2, "doc.get", `{"name":"herdr-app"}`, &doc) {
		return false, errTabName
	}
	if doc.Version == 0 {
		// Core reports an unwritten document as {version:0,value:null}.
		// Only Desktop may create it.
		if string(doc.Value) == "null" {
			return true, nil
		}
		return false, errTabName
	}
	// The rest of the layout belongs to Desktop, including unknown fields and
	// integers wider than a float64 can represent.
	var layout map[string]any
	dec := json.NewDecoder(bytes.NewReader(doc.Value))
	dec.UseNumber()
	if dec.Decode(&layout) != nil || layout == nil {
		return false, errTabName
	}
	tab, waiting := adoptedTab(layout, space, address)
	if tab == nil {
		return waiting, nil
	}
	var terminal struct {
		Address, State string
		Labels         map[string]string
	}
	params, _ := json.Marshal(map[string]string{"terminal": address})
	if !c.call(3, "terminal.get", string(params), &terminal) || terminal.Address != address ||
		terminal.State != stateLive || terminal.Labels[spaceLabel] != space ||
		terminal.Labels["cenci"] != label || terminal.Labels["herdr.tab"] != "" {
		return false, errTabName
	}
	tab["name"] = name
	update, err := json.Marshal(map[string]any{"name": "herdr-app", "version": doc.Version, "value": layout})
	if err != nil {
		return false, errTabName
	}
	reply, ok := c.exchange(4, "doc.set", string(update))
	if !ok {
		return false, errTabName
	}
	if reply.Error != nil {
		var failure struct{ Data struct{ Kind string } }
		if json.Unmarshal(reply.Error, &failure) == nil && failure.Data.Kind == "conflict" {
			return true, nil
		}
		return false, errTabName
	}
	var saved struct{ Version uint64 }
	if json.Unmarshal(reply.Result, &saved) != nil || saved.Version <= doc.Version {
		return false, errTabName
	}
	return false, nil
}

// adoptedTab recognizes only the unnamed, single-pane tab Desktop creates for
// this address. Never move a tab or overwrite a user's name, split or move.
func adoptedTab(layout map[string]any, space, address string) (tab map[string]any, waiting bool) {
	id := "adopt:tb:" + address
	spaces, _ := layout["spaces"].([]any)
	for _, s := range spaces {
		group, _ := s.(map[string]any)
		tabs, _ := group["tabs"].([]any)
		for _, t := range tabs {
			item, _ := t.(map[string]any)
			if item["id"] != id {
				continue
			}
			root, _ := item["root"].(map[string]any)
			children, _ := root["children"].([]any)
			if tab != nil || group["id"] != space || item["name"] != "" ||
				root["type"] != "row" || root["id"] != id || len(children) != 1 {
				return nil, false
			}
			pane, _ := children[0].(map[string]any)
			content, _ := pane["content"].(map[string]any)
			if pane["type"] != "block" || pane["id"] != "adopt:p:"+address || content["terminal"] != address {
				return nil, false
			}
			tab = item
		}
	}
	return tab, tab == nil
}
