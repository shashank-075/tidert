package module

// ToolsChangedNotifier is a module whose tools can change while it runs, and which says so. The runtime reads its
// tools again for that app and user at once, instead of at its next regular reading.
type ToolsChangedNotifier interface {
	OnToolsChanged(tell func(appID, userID string))
}
