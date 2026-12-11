package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type configChoice struct {
	Value string         `json:"value"`
	Name  string         `json:"name"`
	Group []configChoice `json:"options"`
}

type configOption struct {
	ID       string          `json:"id"`
	Category string          `json:"category"`
	Type     string          `json:"type"`
	Current  json.RawMessage `json:"currentValue"`
	Choices  []configChoice  `json:"options"`
}

func (o configOption) selected() string { var s string; _ = json.Unmarshal(o.Current, &s); return s }
func (o configOption) choices() []configChoice {
	var all []configChoice
	for _, choice := range o.Choices {
		if choice.Value != "" {
			all = append(all, choice)
		}
		for _, item := range choice.Group {
			if item.Value != "" {
				all = append(all, item)
			}
		}
	}
	return all
}

type modelVariant struct {
	ID string `json:"modelId"`
}
type configUpdate struct {
	Options []configOption `json:"configOptions"`
	Models  *struct {
		Available []modelVariant `json:"availableModels"`
	} `json:"models"`
}

type ModelChoice struct {
	ID, Name     string
	Efforts      string // ordered available suffixes, such as "lmhe"
	EffortsKnown bool
}
type ModelState struct {
	Choices       []ModelChoice
	CurrentModel  string
	CurrentEffort byte
}

var ErrModelUnavailable = errors.New("model is no longer available")
var ErrEffortUnavailable = errors.New("thinking effort is not available for this model")

const effortOrder = "lmhex"

func EffortName(code byte) string {
	switch code {
	case 'l':
		return "low"
	case 'm':
		return "medium"
	case 'h':
		return "high"
	case 'e':
		return "xhigh"
	case 'x':
		return "max"
	default:
		return ""
	}
}

func EffortCode(value string) byte { return effortCode(value) }

func effortCode(value string) byte {
	switch strings.ToLower(value) {
	case "low":
		return 'l'
	case "medium":
		return 'm'
	case "high":
		return 'h'
	case "xhigh", "extra", "extra-high", "extra_high", "extra high":
		return 'e'
	case "max":
		return 'x'
	default:
		return 0
	}
}

func (c *Client) receiveConfig(raw json.RawMessage) {
	var u configUpdate
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if u.Options != nil {
		c.configOptions = u.Options
	}
	if u.Models != nil {
		c.modelVariants = u.Models.Available
	}
}

func (c *Client) selectors() (configOption, configOption) {
	// Called with c.mu held.
	var model, effort configOption
	for _, o := range c.configOptions {
		if o.Type != "select" || o.ID == "" {
			continue
		}
		switch o.Category {
		case "model":
			if model.ID == "" {
				model = o
			}
		case "thought_level":
			if effort.ID == "" {
				effort = o
			}
		}
	}
	return model, effort
}

func (c *Client) Models() ModelState {
	c.mu.Lock()
	defer c.mu.Unlock()
	model, effort := c.selectors()
	state := ModelState{CurrentModel: model.selected(), CurrentEffort: effortCode(effort.selected())}
	seen := map[string]bool{}
	for _, choice := range model.choices() {
		if seen[choice.Value] {
			continue
		}
		seen[choice.Value] = true
		m := ModelChoice{ID: choice.Value, Name: choice.Name}
		supported := map[byte]bool{}
		if m.ID == state.CurrentModel {
			// The live selector is authoritative for the currently selected model.
			m.EffortsKnown = true
			for _, value := range effort.choices() {
				if code := effortCode(value.Value); code != 0 {
					supported[code] = true
				}
			}
		} else {
			// agy also advertises concrete variant IDs. Use these only to annotate
			// menu items; the dependent selector is revalidated after switching.
			for _, variant := range c.modelVariants {
				if variant.ID == m.ID {
					m.EffortsKnown = true
					continue
				}
				suffix, ok := strings.CutPrefix(variant.ID, m.ID+"-")
				if !ok {
					continue
				}
				if code := effortCode(suffix); code != 0 {
					supported[code] = true
					m.EffortsKnown = true
				}
			}
		}
		for i := 0; i < len(effortOrder); i++ {
			if supported[effortOrder[i]] {
				m.Efforts += string(effortOrder[i])
			}
		}
		state.Choices = append(state.Choices, m)
	}
	return state
}

func (c *Client) settingSnapshot() (string, configOption, configOption) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, e := c.selectors()
	return c.sessionID, m, e
}

func (c *Client) setOption(ctx context.Context, session, id, value string) error {
	if id == "" || value == "" {
		return ErrModelUnavailable
	}
	return c.call(ctx, "session/set_config_option", map[string]string{"sessionId": session, "configId": id, "value": value}, nil)
}

// SelectModel is called between prompts by the adapter. It uses ACP's
// model and thought selectors so it does not reset the conversation.
func (c *Client) SelectModel(ctx context.Context, id string, code byte) error {
	original := c.Models()
	found := false
	for _, m := range original.Choices {
		if m.ID != id {
			continue
		}
		found = true
		if code != 0 && m.EffortsKnown && !strings.ContainsRune(m.Efforts, rune(code)) {
			return ErrEffortUnavailable
		}
		break
	}
	if !found {
		return ErrModelUnavailable
	}
	session, oldModel, oldEffort := c.settingSnapshot()
	switched := id != oldModel.selected()
	change := func() error {
		if switched {
			if err := c.setOption(ctx, session, oldModel.ID, id); err != nil {
				return err
			}
		}
		_, model, effort := c.settingSnapshot()
		if model.selected() != id {
			return errors.New("agy did not confirm the requested model")
		}
		if code == 0 {
			return nil
		}
		for _, choice := range effort.choices() {
			if effortCode(choice.Value) != code {
				continue
			}
			if effort.selected() == choice.Value {
				return nil
			}
			if err := c.setOption(ctx, session, effort.ID, choice.Value); err != nil {
				return err
			}
			_, _, confirmed := c.settingSnapshot()
			if confirmed.selected() != choice.Value {
				return errors.New("agy did not confirm the thinking effort")
			}
			return nil
		}
		return ErrEffortUnavailable
	}
	err := change()
	if err == nil {
		return nil
	}
	// A cancelled RPC can complete after the caller stops waiting. Don't reuse
	// the session with unknown options. Otherwise restore any partial change.
	if ctx.Err() != nil {
		c.Close()
		return ctx.Err()
	}
	if !c.Closed() {
		rollback, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, model, effort := c.settingSnapshot()
		if model.selected() != oldModel.selected() {
			if restoreErr := c.setOption(rollback, session, model.ID, oldModel.selected()); restoreErr != nil {
				c.Close()
				return fmt.Errorf("could not restore previous model: %w", restoreErr)
			}
			_, model, effort = c.settingSnapshot()
			if model.selected() != oldModel.selected() {
				c.Close()
				return errors.New("agy did not restore the prior model")
			}
		}
		if prev := oldEffort.selected(); prev != "" && effort.selected() != prev {
			if restoreErr := c.setOption(rollback, session, effort.ID, prev); restoreErr != nil {
				c.Close()
				return fmt.Errorf("could not restore previous thinking effort: %w", restoreErr)
			}
			_, _, restored := c.settingSnapshot()
			if restored.selected() != prev {
				c.Close()
				return errors.New("agy did not restore the prior effort")
			}
		}
	}
	return err
}
