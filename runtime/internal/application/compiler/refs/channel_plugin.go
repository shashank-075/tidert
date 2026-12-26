package refs

import (
	"fmt"
	"slices"
	"strings"

	bgchannels "github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
)

func (c *checker) checkChannelPlugin(base, name string, p map[string]any) {
	if adapter, _ := p["adapter"].(string); adapter != "" {
		c.emit(diagnostic.CodeBadEnum, base+".adapter",
			fmt.Sprintf("provider %q has both a channel and an adapter: keep one", name), "")
	}
	conversation, _ := p["conversation"].(map[string]any)
	users, _ := conversation["users"].(map[string]any)
	mode, _ := users["mode"].(string)
	// With a resolver, the app's server gives the token of each user.
	if key, _ := conversation["key"].(string); strings.TrimSpace(key) == "" && mode != "resolver" {
		c.emit(diagnostic.CodeMissingRequired, base+".conversation.key",
			fmt.Sprintf("provider %q has no project key, so nobody could be answered: set it from a secret", name), "")
	}
	batch, _ := conversation["batch"].(map[string]any)
	idle, _ := batch["idle"].(string)
	most, _ := batch["max"].(string)
	if _, _, err := (bgchannels.BatchConfig{Idle: idle, Max: most}).Durations(); err != nil {
		c.emit(diagnostic.CodeBadEnum, base+".conversation.batch", fmt.Sprintf("provider %q: %v", name, err), "")
	}
	if events, _ := conversation["events"].(map[string]any); events != nil {
		for _, field := range []string{"url", "secret"} {
			if v, _ := events[field].(string); strings.TrimSpace(v) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".conversation.events."+field,
					fmt.Sprintf("provider %q: events need events.%s", name, field), "")
			}
		}
	}
	answers, _ := conversation["answers"].(string)
	var types []string
	if events, _ := conversation["events"].(map[string]any); events != nil {
		list, _ := events["types"].([]any)
		for _, t := range list {
			types = append(types, fmt.Sprint(t))
		}
	}
	var stopWords []string
	words, _ := conversation["stop_words"].([]any)
	for _, w := range words {
		stopWords = append(stopWords, fmt.Sprint(w))
	}
	pause, _ := conversation["human_pause"].(string)
	checked := bgchannels.ConversationConfig{Answers: answers, StopWords: stopWords, HumanPause: pause, Events: bgchannels.EventsConfig{Types: types}}
	if err := checked.Validate(); err != nil {
		c.emit(diagnostic.CodeBadEnum, base+".conversation", fmt.Sprintf("provider %q: %v", name, err), "")
	}
	if mode == "resolver" {
		resolver, _ := users["resolver"].(map[string]any)
		for _, field := range []string{"url", "secret"} {
			if v, _ := resolver[field].(string); strings.TrimSpace(v) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".conversation.users.resolver."+field,
					fmt.Sprintf("provider %q: users mode resolver needs resolver.%s", name, field), "")
			}
		}
		timeout, _ := resolver["timeout"].(string)
		if _, err := (bgchannels.ResolverConfig{Timeout: timeout}).Wait(); err != nil {
			c.emit(diagnostic.CodeBadEnum, base+".conversation.users.resolver.timeout", fmt.Sprintf("provider %q: %v", name, err), "")
		}
	} else if mode != "" && !slices.Contains(bgchannels.UserModes, mode) {
		c.emit(diagnostic.CodeBadEnum, base+".conversation.users.mode",
			fmt.Sprintf("provider %q: %q is not a users mode (%s)", name, mode, strings.Join(bgchannels.UserModes, ", ")), "")
	}
}
