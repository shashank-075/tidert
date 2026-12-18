package server

import (
	"context"

	"github.com/go-chi/chi/v5"
)

type memberBriefPart func(d *Daemon, ctx context.Context, principal, chanApp, selfHandle string, lead bool) string

type afterTurnHook func(d *Daemon, ctx context.Context, sessionID, appID, userID, userJWT string)

type sessionVerdict func(module, action string) (string, string)

type sessionGuard struct {
	applies func(rootSessionID string) bool
	verdict sessionVerdict
}

var (
	memberBriefParts []memberBriefPart
	afterTurnHooks   []afterTurnHook
	sessionGuards    []sessionGuard
)

func registerMemberBriefPart(part memberBriefPart) {
	memberBriefParts = append(memberBriefParts, part)
}

func registerAfterTurn(hook afterTurnHook) {
	afterTurnHooks = append(afterTurnHooks, hook)
}

func registerSessionGuard(applies func(rootSessionID string) bool, verdict sessionVerdict) {
	sessionGuards = append(sessionGuards, sessionGuard{applies: applies, verdict: verdict})
}

func sessionVerdictsFor(rootSessionID string) []sessionVerdict {
	var out []sessionVerdict
	for _, g := range sessionGuards {
		if g.applies(rootSessionID) {
			out = append(out, g.verdict)
		}
	}
	return out
}

var apiV1Mounts []func(d *Daemon, r chi.Router)

func registerAPIv1Routes(mount func(d *Daemon, r chi.Router), rules ...v1ScopedRoute) {
	apiV1Mounts = append(apiV1Mounts, mount)
	v1Rights = append(v1Rights, rules...)
}

var (
	publicRouteMounts []func(d *Daemon, r chi.Router)
	authedRouteMounts []func(d *Daemon, r chi.Router)
)

func registerRoutes(public, authed func(d *Daemon, r chi.Router)) {
	if public != nil {
		publicRouteMounts = append(publicRouteMounts, public)
	}
	if authed != nil {
		authedRouteMounts = append(authedRouteMounts, authed)
	}
}

type sessionHookSet struct {
	TaskContext func(d *Daemon, sessionID string) map[string]any
	Modules     func(d *Daemon, sessionID string) []string
	ToolGuard   func(d *Daemon, sessionID, toolName string) string

	LocalizeNames func(d *Daemon, sessionID, text string) string
	LanguageNote  func(d *Daemon, sessionID string) string
}

var (
	sessionHooks     sessionHookSet
	moduleSetups     []func(d *Daemon)
	startupHooks     []func(d *Daemon, ctx context.Context)
	userOfflineHooks []func(d *Daemon, userID string)
)

func registerSessionHooks(h sessionHookSet) {
	sessionHooks = h
}

func registerModuleSetup(setup func(d *Daemon)) {
	moduleSetups = append(moduleSetups, setup)
}

func registerStartup(start func(d *Daemon, ctx context.Context)) {
	startupHooks = append(startupHooks, start)
}

func registerUserOffline(hook func(d *Daemon, userID string)) {
	userOfflineHooks = append(userOfflineHooks, hook)
}

func appStateOf[T any](d *Daemon, name string) *T {
	v, _ := d.appState.LoadOrStore(name, new(T))
	return v.(*T)
}

type sessionLabelHooks struct {
	Origins    func(d *Daemon, ctx context.Context, sessionIDs []string) map[string]string
	Ref        func(d *Daemon, ctx context.Context, userID, sessionID string) string
	Background func(d *Daemon, rootSessionID string) bool
}

var sessionLabels sessionLabelHooks

func registerSessionLabels(h sessionLabelHooks) {
	sessionLabels = h
}

var filesWrittenHooks []func(d *Daemon, sessionID string, paths []string)

func registerFilesWritten(hook func(d *Daemon, sessionID string, paths []string)) {
	filesWrittenHooks = append(filesWrittenHooks, hook)
}

func (d *Daemon) filesWritten(sessionID string, paths []string) {
	for _, hook := range filesWrittenHooks {
		hook(d, sessionID, paths)
	}
}

type channelHook func(d *Daemon, ctx context.Context, owner, channelApp, name string) error

var (
	channelDeployedHooks []channelHook
	channelRetiredHooks  []func(d *Daemon, ctx context.Context, owner, channelApp string) error
	agentOfferSources    []func(d *Daemon, ctx context.Context, userID string, inTeam []string) []string
)

func registerChannelLifecycle(deployed channelHook, retired func(d *Daemon, ctx context.Context, owner, channelApp string) error) {
	if deployed != nil {
		channelDeployedHooks = append(channelDeployedHooks, deployed)
	}
	if retired != nil {
		channelRetiredHooks = append(channelRetiredHooks, retired)
	}
}

func registerAgentOffers(source func(d *Daemon, ctx context.Context, userID string, inTeam []string) []string) {
	agentOfferSources = append(agentOfferSources, source)
}

func (d *Daemon) agentsOffered(ctx context.Context, userID string, inTeam []string) []string {
	out := []string{}
	for _, source := range agentOfferSources {
		out = append(out, source(d, ctx, userID, inTeam)...)
	}
	return out
}
