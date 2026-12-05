package native

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

const modelControlTimeout = 12 * time.Second

// Codex exposes the selectable provider-model slug separately from the
// preset's display name and ID. Scope the list to the thread's provider.
func (w *harnessWorker) codexModels(ctx context.Context, provider string) ([]string, error) {
	var ids []string
	seen := make(map[string]bool)
	cursors := make(map[string]bool)
	cursor := ""
	for {
		params := args{"includeHidden": false, "limit": 100}
		if provider != "" {
			params["modelProvider"] = provider
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		page, err := w.call(ctx, "model/list", params)
		if err != nil {
			return nil, err
		}
		rows, ok := page["data"].([]any)
		if !ok {
			return nil, errors.New("invalid Codex model list")
		}
		for _, raw := range rows {
			row := object(raw)
			slug := text(row["model"])
			if slug == "" {
				slug = text(row["id"])
			}
			if core.ValidModelIdentifier(slug) && !truth(row["hidden"]) && !seen[slug] {
				ids = append(ids, slug)
				seen[slug] = true
			}
		}
		cursor = text(page["nextCursor"])
		if cursor == "" {
			return ids, nil
		}
		if cursors[cursor] || len(cursors) >= 64 || len(ids) > 4096 {
			return nil, errors.New("Codex model directory did not finish within the pagination limit")
		}
		cursors[cursor] = true
	}
}

// ACP configOptions exposes model choice separately from thinking level.
// Older implementations only return models.availableModels.
func agyModelOptions(result args) (core.NativeModelOptions, string, bool) {
	for _, raw := range array(result["configOptions"]) {
		option := object(raw)
		key := text(option["id"])
		if key == "" || (key != "model" && option["category"] != "model") {
			continue
		}
		list := core.NativeModelOptions{Current: text(option["currentValue"])}
		seen := map[string]bool{}
		add := func(row args) {
			id := text(row["value"])
			if core.ValidModelIdentifier(id) && !seen[id] {
				seen[id] = true
				list.IDs = append(list.IDs, id)
			}
		}
		for _, entry := range array(option["options"]) {
			row := object(entry)
			add(row)
			for _, member := range array(row["options"]) {
				add(object(member))
			}
		}
		return list, key, true
	}
	models := object(result["models"])
	if models == nil {
		return core.NativeModelOptions{}, "", false
	}
	list := core.NativeModelOptions{Current: text(models["currentModelId"])}
	seen := map[string]bool{}
	for _, raw := range array(models["availableModels"]) {
		id := text(object(raw)["modelId"])
		if core.ValidModelIdentifier(id) && !seen[id] {
			seen[id] = true
			list.IDs = append(list.IDs, id)
		}
	}
	return list, "", true
}

func (w *harnessWorker) NativeModels(ctx context.Context) (core.NativeModelOptions, error) {
	ctx, cancel := context.WithTimeout(ctx, modelControlTimeout)
	defer cancel()
	w.mu.Lock()
	if w.stopping || w.host.ctx.Err() != nil {
		w.mu.Unlock()
		return core.NativeModelOptions{}, errWorkerUnavailable
	}
	options := w.models
	options.IDs = slices.Clone(options.IDs)
	provider := w.modelProvider
	w.mu.Unlock()
	if w.harness == "codex" {
		ids, err := w.codexModels(ctx, provider)
		if err != nil {
			return core.NativeModelOptions{}, err
		}
		options.IDs = ids
	}
	if !core.ValidModelIdentifier(options.Current) || len(options.IDs) == 0 {
		return core.NativeModelOptions{}, errors.New("native CLI did not provide a current model and a selectable model list")
	}
	return options, nil
}

func (w *harnessWorker) SelectNativeModel(ctx context.Context, id string) error {
	if !core.ValidModelIdentifier(id) {
		return errors.New("invalid native model ID")
	}
	ctx, cancel := context.WithTimeout(ctx, modelControlTimeout)
	defer cancel()
	w.modelMu.Lock()
	defer w.modelMu.Unlock()
	w.mu.Lock()
	if w.stopping || w.turn != nil || w.host.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("model selection requires an idle native session")
	}
	nativeID := w.nativeID
	w.mu.Unlock()
	options, err := w.NativeModels(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(options.IDs, id) {
		return errors.New("model is not in the CLI's available options")
	}
	if w.harness == "agy" && options.Current != id {
		w.mu.Lock()
		w.selectingModel = true
		w.mu.Unlock()
		defer func() { w.mu.Lock(); w.selectingModel = false; w.mu.Unlock() }()
		if err = w.setAgyModel(ctx, nativeID, id); err != nil {
			// A written control with a lost reply may already have changed the
			// native model. Only a fresh worker can restore the recorded choice.
			w.host.beginStop()
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping || w.host.ctx.Err() != nil {
		return errWorkerUnavailable
	}
	w.models.Current = id
	w.modelOverride = id
	return nil
}

func (w *harnessWorker) setAgyModel(ctx context.Context, session, id string) error {
	w.mu.Lock()
	options := w.models
	key := w.agyModelOption
	w.mu.Unlock()
	if !slices.Contains(options.IDs, id) {
		return errors.New("saved model is unavailable for this Antigravity session")
	}
	if options.Current == id {
		return nil
	}
	if key == "" {
		// Deprecated ACP model selectors use the same ID for the request
		// and acknowledged selection. Never send a legacy display name.
		if _, err := w.call(ctx, "session/set_model", args{"sessionId": session, "modelId": id}); err != nil {
			return err
		}
		w.mu.Lock()
		w.models.Current = id
		w.mu.Unlock()
		return nil
	}
	reply, err := w.call(ctx, "session/set_config_option", args{"sessionId": session, "configId": key, "value": id})
	if err != nil {
		return err
	}
	next, selectedKey, ok := agyModelOptions(reply)
	if !ok || selectedKey != key || next.Current != id || !slices.Contains(next.IDs, id) {
		return errors.New("Antigravity did not confirm the selected model")
	}
	w.mu.Lock()
	w.models = next
	w.mu.Unlock()
	return nil
}
