package server

import (
	"net/http"
	"strings"

	bashmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/bash"

	"github.com/go-chi/chi/v5"
)

// "service" lets a caller confirm it is actually talking to tided before
// adopting whatever answered on a candidate port - see the desktop launcher's
// daemonAnswers() (electron/main.js), which ports get reused across restarts
// and any other local process that happens to serve 200 on /health would
// otherwise be silently adopted. A static byte literal on purpose: this is on
// the hot path for the desktop app's cold-start port probe, so no JSON
// encoding or allocation beyond the slice itself.
func livenessHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok","service":"tided"}`))
}

func (d *Daemon) readinessHandler(w http.ResponseWriter, r *http.Request) {
	if d.cfg == nil || !d.cfg.Server.Cloud {
		livenessHandler(w, r)
		return
	}
	if err := bashmod.SandboxHealth(); err != nil {
		if d.logger != nil {
			d.logger.Warn("readiness: sandbox check failed", "err", err.Error())
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "degraded", "service": "tided", "sandbox": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "tided", "sandbox": "ok"})
}

func (d *Daemon) MountAPI() {
	r := d.httpSrv.Router()

	r.Get("/health", livenessHandler)
	r.Get("/ready", d.readinessHandler)

	d.mountAPIv1(r)

	if d.cfg != nil && d.cfg.PublicAPI.Enabled {
		d.mountPublishedPublic(r)
	}
	r.With(d.panicRecoverer).Get("/api/public/whatsapp/{line_id}", d.whatsappVerify)
	r.With(d.panicRecoverer).Post("/api/public/whatsapp/{line_id}", d.whatsappInbound)
	r.With(d.panicRecoverer).Post("/api/public/telegram/{line_id}", d.telegramInbound)
	d.mountVerticalsPublic(r)
	d.mountTokenExchange(r)
	d.mountChannelWebhooks(r)
	r.With(d.panicRecoverer).Get("/api/public/meta/app", d.metaAppVerify)
	r.With(d.panicRecoverer).Post("/api/public/meta/app", d.metaAppInbound)
	r.With(d.panicRecoverer).Get("/api/public/meta/callback", d.metaCallback)
	r.With(d.panicRecoverer).Get("/api/public/meta/{page_id}", d.metaVerify)
	r.With(d.panicRecoverer).Post("/api/public/meta/{page_id}", d.metaInbound)

	r.With(d.panicRecoverer).Get(
		"/api/apps/{app_id}/sessions/{session_id}/workspace/download/*",
		d.serveWorkspaceDownload,
	)
	r.With(d.panicRecoverer).Get(
		"/api/apps/{app_id}/web-static/*",
		d.serveAppWeb,
	)

	r.With(d.panicRecoverer).Get("/api/apps/{app_id}/oauth/callback", d.mcpOAuthCallback)
	r.With(d.panicRecoverer).Get("/api/oauth/mcp/callback", d.mcpOAuthCallback)

	for _, mount := range publicRouteMounts {
		mount(d, r)
	}

	r.Group(func(r chi.Router) {
		r.Use(d.panicRecoverer)
		r.Use(apiNoStore)
		r.Use(jwtAuthMiddleware(d.jwtVerifier, d.cfg.Auth.DevMode, d.exchangeCredential))
		r.Use(authMiddleware)
		r.Use(embedUserGuard)
		r.Use(d.hostUserGuard)
		if d.jwtVerifier != nil {
			r.Use(d.keepAnsweringWhenAway)
		}
		r.Use(d.sessionAppGuard)
		r.Use(d.actAsMiddleware)
		r.Use(d.perUserRateLimit)
		r.Use(d.moduleScope)
		for _, mount := range authedRouteMounts {
			mount(d, r)
		}

		if d.cfg != nil && d.cfg.PublicAPI.Enabled {
			d.mountPublishedProjects(r)
		}

		r.Post("/api/apps/{app_id}/blobs", d.uploadBlob)
		r.Get("/api/apps/{app_id}/blobs/{hash}", d.getBlob)

		r.Post("/api/transcribe", d.transcribeAudio)

		// User-scoped: delete a published app (Craft settings → My sites), all the
		// way to Cloudflare (site + database + custom domain), to free a slot.
		// Listing is the pre-existing GET /api/deployments (listMyDeployments).

		r.Get("/api/apps/{app_id}/channel/main", d.getChannelMain)
		r.Get("/api/apps/{app_id}/channel/threads/meta", d.getChannelThreadsMeta)
		r.Get("/api/apps/{app_id}/visitors", d.listVisitorSessions)
		r.Route("/api/apps/{app_id}/sessions", func(r chi.Router) {
			r.Get("/", d.listSessions)
			r.Post("/", d.createSession)
			r.Get("/search", d.searchSessions)

			r.Route("/{session_id}", func(r chi.Router) {
				r.Get("/", d.getSession)
				r.Patch("/", d.renameSession)
				r.Delete("/", d.deleteSession)
				r.Get("/model", d.getSessionModel)
				r.Put("/model", d.putSessionModel)
				r.Put("/identity", d.setSessionIdentity)
				r.Get("/history", d.getHistory)
				r.Get("/events", d.getEvents)
				r.Get("/state", d.getState)
				r.Get("/memory", d.getMemory)
				r.Get("/agents", d.getAgents)
				r.Post("/agents/{agent_id}/cancel", d.cancelAgent)
				r.Get("/queue", d.getQueue)
				r.Post("/queue/clear", d.clearQueue)
				r.Delete("/queue/{entry_id}", d.deleteQueueEntry)

				r.Post("/messages", d.postMessage)
				r.Post("/abort", d.abortTurn)
				r.Post("/compact", d.compactSession)

				r.Get("/feedback", d.getFeedback)
				r.Post("/feedback", d.postFeedback)
				r.Get("/pins", d.getPins)
				r.Post("/pins", d.postPin)
				r.Get("/channel/members", d.getChannelMembers)
				r.Get("/reactions", d.getReactions)
				r.Post("/reactions", d.postReaction)

				r.Get("/tasks", d.listBackgroundTasks)
				r.Post("/tasks/{task_id}/cancel", d.cancelBackgroundTask)

				r.Get("/github/status", d.githubStatus)
				r.Post("/github/link", d.githubLink)
				r.Post("/github/push", d.githubPush)
				r.Post("/github/clone", d.githubClone)
				r.Post("/github/create", d.githubCreate)
				r.Post("/github/pull", d.githubPull)
				// Build-time env vars → workdir .env.local (agent bakes at build).
				r.Get("/env-vars", d.envVarsList)
				r.Post("/env-vars", d.envVarsSet)
				r.Delete("/env-vars/{key}", d.envVarsDelete)
				r.Post("/fork", d.forkSession)
				r.Get("/export", d.exportSession)
			})
		})

		r.Get("/api/apps/{app_id}/approvals", d.listApprovals)
		r.Get("/api/apps/{app_id}/functions", d.listAppFunctions)
		r.Get("/api/apps/{app_id}/functions/runs", d.appFunctionRuns)
		r.Post("/api/apps/{app_id}/functions/{name}/test", d.testAppFunction)
		r.Get("/api/apps/{app_id}/functions/access", d.appFunctionsAccess)
		r.Post("/api/apps/{app_id}/functions/{name}/call", d.callScreenFunction)
		r.Post("/api/apps/{app_id}/approve", d.resolveApproval)

		r.Get("/api/apps/{app_id}/required-secrets", d.requiredSecrets)
		r.Get("/api/apps/{app_id}/channel-secrets", d.appChannelSecrets)
		r.Get("/api/apps/{app_id}/channel-secret", d.appChannelSecretValue)
		r.Post("/api/apps/{app_id}/channels/test", d.appChannelTest)
		r.Put("/api/auth/background-token", d.setBackgroundToken)
		r.Get("/api/apps/{app_id}/secrets", d.listSecrets)
		r.Get("/api/apps/{app_id}/secrets/{key}", d.getSecret)
		r.Put("/api/apps/{app_id}/secrets", d.setSecrets)
		r.Put("/api/apps/{app_id}/secrets/{key}", d.setSecret)
		r.Delete("/api/apps/{app_id}/secrets/{key}", d.deleteSecret)
		r.Post("/api/apps/{app_id}/provision", d.provisionAppTriggers)

		r.Get("/api/apps/{app_id}/model-defaults", d.getModelDefaults)
		r.Put("/api/apps/{app_id}/model-defaults", d.putModelDefaults)

		r.Get("/api/apps/{app_id}/module-settings", d.appModuleSettings)
		r.Put("/api/apps/{app_id}/modules/{module_id}/config", d.setAppModuleConfig)

		r.Get("/api/credentials", d.credentialsList)
		r.Post("/api/credentials", d.credentialsCreate)
		r.Get("/api/credentials/providers", d.credentialsProviders)
		r.Get("/api/credentials/models", d.credentialsModels)
		r.Post("/api/credentials/test", d.credentialsTest)
		r.Get("/api/credentials-grants", d.credentialsGrants)
		r.Post("/api/credentials/copilot/device/start", d.credentialsCopilotStart)
		r.Get("/api/credentials/copilot/device/status", d.credentialsCopilotStatus)
		r.Get("/api/credentials/copilot/models", d.credentialsCopilotModels)
		r.Put("/api/credentials/{id}", d.credentialsUpdate)
		r.Delete("/api/credentials/{id}", d.credentialsDelete)
		r.Post("/api/credentials/{id}/refresh", d.credentialsRefresh)

		r.Get("/api/apps/{app_id}/diagnostics", d.diagnostics)
		r.Get("/api/apps/{app_id}/status", d.appStatus)
		r.Get("/api/apps/{app_id}/errors", d.appErrors)
		r.Get("/api/apps/{app_id}/ui-config", d.uiConfig)
		r.Get("/api/apps/{app_id}/deploy-status", d.deployStatus)

		r.Get("/api/daemon/stats", d.daemonStats)
		r.Get("/api/daemon/config", d.getAdminConfig)
		r.Patch("/api/daemon/config", d.patchAdminConfig)
		r.Post("/api/daemon/restart", d.restartDaemon)
		r.Get("/api/daemon/embeddings-status", d.getEmbeddingsStatus)
		r.Post("/api/daemon/embeddings-status/retry", d.retryEmbeddingsDownload)
		r.Get("/api/daemon/runtime-status", d.getRuntimeStatus)
		r.Post("/api/daemon/runtime-status/retry", d.retryLLMWorker)

		// Connector Hub proxy (new connectors backend). Thin pass-through that
		// adds the caller's identity + the Hub service secret.
		r.Get("/api/connectors", d.connectorsList)
		r.Get("/api/connectors/triggers", d.connectorsTriggers)
		r.Get("/api/connectors/connect", d.connectorsConnect)
		r.Post("/api/connectors/connect-key", d.connectorsConnectKey)
		r.Get("/api/connectors/banks", d.connectorsBanks)
		r.Post("/api/connectors/disconnect", d.connectorsDisconnect)
		r.Post("/api/connectors/associate", d.connectorsAssociate)
		r.Delete("/api/connectors/associate", d.connectorsAssociate)

		r.Post("/api/github/oauth/start", d.githubOAuthStart)
		r.Get("/api/github/repos", d.githubRepos)

		r.Route("/api/mcp", func(r chi.Router) {

			r.Post("/probe", d.mcpProbe)
			r.Post("/probe/call", d.mcpProbeCall)

			r.Post("/servers", d.mcpInstallServer)
			r.Get("/servers", d.mcpListServers)
			r.Get("/servers/{id}", d.mcpGetServer)
			r.Put("/servers/{id}", d.mcpUpdateServer)
			r.Delete("/servers/{id}", d.mcpDeleteServer)
			r.Post("/servers/{id}/test", d.mcpTestServer)
			r.Post("/servers/{id}/connect", d.mcpConnectServer)
		})

		d.mountAppRoutes(r)

		r.Post("/api/teams", d.createTeam)
		r.Get("/api/teams", d.listMyTeams)
		r.Get("/api/teams/{team_id}", d.getTeam)
		r.Delete("/api/teams/{team_id}", d.deleteTeam)
		r.Get("/api/teams/{team_id}/members", d.listTeamMembers)
		r.Post("/api/teams/{team_id}/members", d.addTeamMember)
		r.Delete("/api/teams/{team_id}/members/{user_id}", d.removeTeamMember)

		r.Post("/api/kb", d.createKB)
		r.Get("/api/kb", d.listKB)
		r.Get("/api/kb/usage", d.kbUsage)
		r.Get("/api/kb/source-items", d.listKBConnectorItems)
		r.Get("/api/kb/attached/{app_id}", d.listAttachedKBs)
		r.Get("/api/kb/{kb_id}", d.getKB)
		r.Patch("/api/kb/{kb_id}", d.updateKB)
		r.Delete("/api/kb/{kb_id}", d.deleteKB)
		r.Get("/api/kb/{kb_id}/grants", d.listKBGrants)
		r.Put("/api/kb/{kb_id}/grants", d.setKBGrants)
		r.Get("/api/kb/{kb_id}/documents", d.listKBDocuments)
		r.Post("/api/kb/{kb_id}/documents", d.uploadKBDocument)
		r.Post("/api/kb/{kb_id}/website", d.addKBWebsite)
		r.Post("/api/kb/{kb_id}/connector", d.addKBConnector)
		r.Delete("/api/kb/{kb_id}/documents/{doc_id}", d.deleteKBDocument)
		r.Post("/api/kb/{kb_id}/documents/{doc_id}/reindex", d.reindexKBDocument)
		r.Put("/api/kb/{kb_id}/documents/{doc_id}/schedule", d.setKBDocumentSchedule)
		r.Post("/api/kb/{kb_id}/query", d.queryKB)

		r.Get("/api/identities", d.listIdentities)
		r.Get("/api/company-profile", d.getCompanyProfile)
		r.Patch("/api/company-profile", d.patchCompanyProfile)
		r.Post("/api/company-profile/files/{field}", d.uploadCompanyFile)
		r.Get("/api/company-profile/files/{field}", d.getCompanyFile)
		r.Post("/api/identities", d.createIdentity)
		r.Get("/api/identities/resolve/{handle}", d.resolveIdentity)
		r.Patch("/api/identities/{identity_id}", d.updateIdentity)
		r.Post("/api/identities/{identity_id}/archive", d.archiveIdentity)
		r.Post("/api/identities/{identity_id}/unarchive", d.unarchiveIdentity)

		if d.cfg.Auth.DevMode {
			r.Post("/api/_dev/invoke", d.devInvoke)
		}

		r.Post("/api/apps/{app_id}/sessions/{session_id}/tools/execute", d.devToolExecute)
		r.Get("/api/apps/{app_id}/tools/surface", d.devToolSurface)
		r.Get("/api/apps/{app_id}/tools/catalog", d.appToolCatalog)
		d.mountVerticalsAuthed(r)
		r.Get("/api/meta/pages", d.listMetaPages)
		r.Post("/api/meta/connect", d.metaConnectStart)
		r.Get("/api/meta/connect/pick", d.metaConnectPick)
		r.With(d.keepAnsweringWhenAway).Post("/api/meta/connect/finish", d.metaConnectFinish)
		r.Get("/api/meta/whatsapp/config", d.metaWhatsAppConfig)
		r.With(d.keepAnsweringWhenAway).Post("/api/meta/whatsapp/finish", d.metaWhatsAppFinish)
		r.With(d.keepAnsweringWhenAway).Post("/api/meta/pages", d.createMetaPage)
		r.Patch("/api/meta/pages/{id}", d.updateMetaPage)
		r.Post("/api/meta/pages/{id}/disconnect", d.disconnectMetaPage)
		r.Get("/api/team/channels/{app_id}/budgets", d.getChannelBudgets)
		r.With(d.keepAnsweringWhenAway).Post("/api/whatsapp/lines", d.createWhatsAppLine)
		r.Get("/api/whatsapp/lines", d.listWhatsAppLines)
		r.Patch("/api/whatsapp/lines/{line_id}", d.toggleWhatsAppLine)
		r.Post("/api/whatsapp/lines/{line_id}/disconnect", d.disconnectWhatsAppLine)
		r.With(d.keepAnsweringWhenAway).Post("/api/telegram/lines", d.createTelegramLine)
		r.Get("/api/telegram/lines", d.listTelegramLines)
		r.Patch("/api/telegram/lines/{line_id}", d.toggleTelegramLine)
		r.Get("/api/me/timezone", d.getMyTimezone)
		r.Put("/api/me/timezone", d.putMyTimezone)

		r.Get("/api/events/recent", d.handleEventsRecent)

		d.mountStubs(r)
	})
}

func (d *Daemon) mountAppRoutes(r chi.Router) {
	r.Post("/api/apps/install", d.installApp)
	r.Post("/api/apps/{app_id}/join", d.joinApp)
	r.Post("/api/apps/{app_id}/leave", d.leaveApp)
	r.Get("/api/team/agents", d.listTeamAgents)
	r.Post("/api/apps/{app_id}/connections", d.createAppConnection)
	r.Delete("/api/apps/{app_id}/connections/{provider}", d.deleteAppConnection)
	r.Get("/api/apps/{app_id}/credentials/manifest", d.credentialsManifest)
	r.Post("/api/apps/{app_id}/upgrade", d.upgradeApp)
	r.Post("/api/apps/{app_id}/uninstall", d.uninstallApp)
	r.Delete("/api/apps/{app_id}", d.uninstallApp)
	r.Post("/api/apps/{app_id}/enable", d.enableApp)
	r.Post("/api/apps/{app_id}/disable", d.disableApp)
	r.Post("/api/apps/{app_id}/remove", d.removeApp)
	r.Post("/api/apps/{app_id}/share", d.shareAppWithTeam)
	r.Put("/api/apps/{app_id}/byok", d.setAppBYOK)
	r.Post("/api/apps/{app_id}/copy", d.copyApp)
	r.Put("/api/apps/{app_id}/display-name", d.setAppDisplayName)
	r.Post("/api/apps/{app_id}/reload", d.reloadApp)

	r.Get("/api/apps/{app_id}/requirements", d.getRequirements)
	r.Post("/api/apps/{app_id}/requirements/provision", d.provisionRequirements)

	r.Get("/api/apps", d.listApps)
	r.Get("/api/apps/disabled", d.listDisabledApps)
	r.Get("/api/apps/health", d.appsHealth)
	r.Get("/api/apps/{app_id}", d.getApp)
	r.Get("/api/apps/{app_id}/last-used", d.getAppLastUsed)
	r.Get("/api/apps/{app_id}/manifest", d.getManifest)
	r.Get("/api/apps/{app_id}/docs", d.getAppDocs)
	r.Get("/api/apps/{app_id}/docs/{page_id}", d.getAppDocsPage)

	r.Get("/api/apps/{app_id}/icon", d.serveIcon)
	r.Get("/api/apps/{app_id}/files", d.listFiles)
	r.Get("/api/apps/{app_id}/assets/*", d.serveAsset)
	r.Get("/api/apps/{app_id}/index", d.getIndex)
}

func (d *Daemon) mountStubs(r chi.Router) {
	r.Get("/api/apps/{app_id}/sessions/{session_id}/voice/audio", d.voiceAudioWS)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/voice/room", d.openVoiceRoom)

	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/changes", d.getWorkspaceChanges)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/diff", d.getWorkspaceDiff)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/tree", d.getWorkspaceTree)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/search", d.getWorkspaceSearch)
	// Page control: the visitor's own browser answering what it was asked.
	r.Post("/api/apps/{app_id}/sessions/{session_id}/page/attach", d.postPageAttach)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/page/detach", d.postPageDetach)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/page/response", d.postPageResponse)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/channel/post", d.postChannelMessage)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/fileop", d.workspaceFileOp)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/trash", d.getWorkspaceTrash)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/find", d.getWorkspaceFind)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/trash/restore", d.postWorkspaceTrashRestore)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/history", d.getWorkspaceHistory)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/revert", d.postWorkspaceRevert)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/files/{filepath}/history", d.getWorkspaceFileHistory)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/files/{filepath}/revert", d.postWorkspaceFileRevert)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/files/*", d.getWorkspaceFile)
	r.Put("/api/apps/{app_id}/sessions/{session_id}/workspace/files/*", d.putWorkspaceFile)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/files/approve", d.postWorkspaceApprove)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/files/approve-all", d.postWorkspaceApproveAll)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/files/approve-hunks", d.postWorkspaceApproveHunks)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/files/reject", d.postWorkspaceReject)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/files/reject-hunks", d.postWorkspaceRejectHunks)
	r.Post("/api/apps/{app_id}/sessions/{session_id}/workspace/commit", d.postWorkspaceCommit)

	r.Get("/api/apps/{app_id}/templates", d.listTemplates)
	r.Get("/api/apps/{app_id}/skills", d.listSkills)
	r.Post("/api/apps/{app_id}/skills", d.createSkill)
	r.Patch("/api/apps/{app_id}/skills/{skill_id}", d.updateSkill)
	r.Delete("/api/apps/{app_id}/skills/{skill_id}", d.deleteSkill)
	r.Get("/api/apps/{app_id}/snippets", d.listSnippets)
	r.Post("/api/apps/{app_id}/snippets", d.createSnippet)
	r.Patch("/api/apps/{app_id}/snippets/{snippet_id}", d.updateSnippet)
	r.Delete("/api/apps/{app_id}/snippets/{snippet_id}", d.deleteSnippet)
	r.Get("/api/apps/{app_id}/oauth/authorize", d.mcpOAuthAuthorize)
	r.Post("/api/apps/{app_id}/mcp/{server_id}/oauth-token", d.mcpOAuthTokenSet)
	r.Delete("/api/apps/{app_id}/mcp/{server_id}/oauth-token", d.mcpOAuthTokenRevoke)
	r.Get("/api/apps/{app_id}/mcp/pending-oauth", d.mcpPendingOAuth)
	r.Post("/api/apps/{app_id}/invoke", d.invokeOneShotApp)
	r.Get("/api/apps/{app_id}/agent-sessions", d.agentSessionsForPicker)
	r.Get("/api/apps/{app_id}/channels/health", d.appChannelsHealth)
}

func apiNoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}
