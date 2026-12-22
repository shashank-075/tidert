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
	if key, _ := conversation["key"].(string); strings.TrimSpace(key) == "" {
		c.emit(diagnostic.CodeMissingRequired, base+".conversation.key",
			fmt.Sprintf("provider %q has no project key, so nobody could be answered: set it from a secret", name), "")
	}
	users, _ := conversation["users"].(map[string]any)
	if mode, _ := users["mode"].(string); mode != "" && !slices.Contains(bgchannels.UserModes, mode) {
		c.emit(diagnostic.CodeBadEnum, base+".conversation.users.mode",
			fmt.Sprintf("provider %q: %q is not a users mode (%s)", name, mode, strings.Join(bgchannels.UserModes, ", ")), "")
	}
}
