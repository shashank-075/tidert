package channels

import "github.com/tidert/tidert/runtime/pkg/feature"

// Plugins turns on the providers that name a channel plugin.
var Plugins = feature.Register("channel_plugins", feature.Spec{
	Stage: feature.Experimental, Since: "0.1.0", Owner: "runtime",
	Description: "channels as plugins: an app's providers may name a channel plugin with channel:",
})

// PluginsEnv carries the gate from the daemon to the background service it starts.
const PluginsEnv = "TIDE_FEATURES__CHANNEL_PLUGINS"

// UserModes are the values of conversation.users.mode.
var UserModes = []string{"linked", "allowlist", "open", "resolver"}
