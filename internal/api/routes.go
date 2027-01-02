package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	defaultEventLimit = 500
	maxEventLimit     = 5000
	maxListLimit      = 1000
)

func (s *Server) routes() {
	am := http.NewServeMux()
	am.HandleFunc("GET "+apiPrefix+"/auth/state", s.auth.handleState)
	am.HandleFunc("POST "+apiPrefix+"/auth/register/begin", s.auth.handleRegisterBegin)
	am.HandleFunc("POST "+apiPrefix+"/auth/register/finish", s.auth.handleRegisterFinish)
	am.HandleFunc("POST "+apiPrefix+"/auth/login/begin", s.auth.handleLoginBegin)
	am.HandleFunc("POST "+apiPrefix+"/auth/login/finish", s.auth.handleLoginFinish)
	am.HandleFunc("POST "+apiPrefix+"/auth/logout", s.auth.handleLogout)
	am.HandleFunc("POST "+apiPrefix+"/auth/invite", s.auth.handleInvite)
	// The routes below need a login, which their handlers check themselves:
	// this mux is the one that is reachable without.
	am.HandleFunc("POST "+apiPrefix+"/auth/reauth/begin", s.auth.handleReauthBegin)
	am.HandleFunc("POST "+apiPrefix+"/auth/reauth/finish", s.auth.handleReauthFinish)
	am.HandleFunc("GET "+apiPrefix+"/auth/passkeys", s.auth.handlePasskeys)
	am.HandleFunc("DELETE "+apiPrefix+"/auth/passkeys/{id}", s.auth.handlePasskeyDelete)
	s.authMux = am

	m := http.NewServeMux()
	// Every route names who may call it (access.go). A rule sees the path
	// only; what the body names is checked by the handler.
	h := func(pattern string, may rule, fn http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		s.routeList = append(s.routeList, pattern)
		m.HandleFunc(method+" "+apiPrefix+path, s.guarded(may, fn))
	}
	// once is h for what must not be done twice when it is sent again
	// (once.go).
	once := func(pattern string, may rule, fn http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		s.routeList = append(s.routeList, pattern)
		m.HandleFunc(method+" "+apiPrefix+path, s.once(s.guarded(may, fn)))
	}

	h("GET /users", ruleOpen, s.listUsers)
	h("PATCH /users/{id}", ruleCan(access.ManageUsers), s.updateUser)
	h("DELETE /users/{id}", ruleCan(access.ManageUsers), s.deleteUser)
	h("POST /users/{id}/unblock", ruleCan(access.ManageUsers), s.unblockUser)
	h("POST /users/{id}/passkey-link", ruleCan(access.ManageUsers), s.invitePasskey)
	h("GET /guard/reports", ruleOpen, s.listGuardReports)
	once("POST /guard/reports/{id}/close", ruleOpen, s.closeGuardReport)
	once("POST /guard/reports/{id}/deliver", ruleOpen, s.deliverGuardReport)
	h("GET /approvals", ruleOpen, s.listApprovals)
	once("POST /approvals/{id}/approve", ruleOpen, s.approve)
	once("POST /approvals/{id}/refuse", ruleOpen, s.refuseApproval)
	h("GET /approvals/{id}/images/{name}", ruleOpen, s.approvalImage)
	h("GET /projects/{id}/trusted", ruleOn(access.Project, access.Read), s.getTrusted)
	h("PUT /projects/{id}/trusted", ruleOn(access.Project, access.Read), s.putTrusted)
	h("GET /invites", ruleCan(access.ManageUsers), s.listInvites)
	h("POST /invites", ruleCan(access.ManageUsers), s.createInvite)
	h("DELETE /invites/{id}", ruleCan(access.ManageUsers), s.deleteInvite)
	h("GET /shares", ruleOpen, s.listShares)
	h("PUT /shares/{kind}/{id}", ruleOpen, s.putShare)

	h("GET /meta", ruleOpen, s.meta)
	h("GET /overview", ruleOpen, s.overview)
	h("GET /server", ruleCan(access.ManageInstance), s.serverStatus)
	h("GET /settings/rules", ruleCan(access.ManageSettings), s.getRules)
	h("PUT /settings/rules", ruleCan(access.ManageSettings), s.putRules)
	h("GET /settings/checks", ruleCan(access.ManageSettings), s.getChecks)
	h("PUT /settings/checks", ruleCan(access.ManageSettings), s.putChecks)
	h("GET /projects/{id}/checks", ruleOn(access.Project, access.Read), s.projectChecks)
	h("GET /settings/integrations", ruleCan(access.ManageSettings), s.getIntegrations)
	h("PUT /settings/integrations/github", ruleCan(access.ManageSettings), s.putGitHubIntegration)
	once("POST /settings/integrations/github/accounts", ruleCan(access.ManageSettings), s.addGitHubAccount)
	h("PUT /settings/integrations/github/accounts/{id}", ruleCan(access.ManageSettings), s.putGitHubAccount)
	h("DELETE /settings/integrations/github/accounts/{id}", ruleCan(access.ManageSettings), s.deleteGitHubAccount)
	// Everybody's own: who the commits made on their request name.
	h("GET /me/git", ruleOpen, s.getMyGit)
	h("PUT /me/git", ruleOpen, s.putMyGit)
	once("POST /me/git/key", ruleOpen, s.newMyGitKey)
	h("DELETE /me/git/key", ruleOpen, s.deleteMyGitKey)
	h("GET /me/seen", ruleOpen, s.getSeen)
	h("PUT /me/seen", ruleOpen, s.putSeen)
	h("PUT /settings/integrations/git", ruleCan(access.ManageSettings), s.putGitIdentity)

	h("GET /settings/backups", ruleCan(access.ManageSettings), s.getBackupSettings)
	h("PUT /settings/backups/{kind}", ruleCan(access.ManageSettings), s.putBackupSettings)
	h("DELETE /settings/backups/{kind}", ruleCan(access.ManageSettings), s.deleteBackupSettings)
	h("POST /settings/backups/state/confirm", ruleCan(access.ManageSettings), s.confirmBackupPassword)
	h("POST /settings/backups/state/try", ruleCan(access.ManageSettings), s.tryBackup)
	h("POST /settings/backups/{kind}/test", ruleCan(access.ManageSettings), s.testBackup)
	once("POST /settings/backups/{kind}/run", ruleCan(access.ManageSettings), s.runBackup)

	h("GET /projects", ruleOpen, s.listProjects)
	once("POST /projects", ruleCan(access.CreateProjects), s.createProject)
	h("GET /projects/{id}", ruleOn(access.Project, access.Read), s.getProject)
	h("DELETE /projects/{id}", ruleOn(access.Project, access.Manage), s.archiveProject)
	once("POST /projects/{id}/delete", ruleOn(access.Project, access.Manage), s.deleteProject) // see deletedBefore
	h("PATCH /projects/{id}", ruleOn(access.Project, access.Manage), s.updateProject)
	// It may create a repository, so it takes the right to create projects as
	// well. An existing one: see errExistingRepo.
	h("PUT /projects/{id}/repository", ruleAll(ruleOn(access.Project, access.Manage), ruleCan(access.CreateProjects)), s.setRepository)
	h("GET /projects/{id}/export/look", ruleOn(access.Project, access.Manage), s.exportLook)
	h("GET /projects/{id}/export", ruleOn(access.Project, access.Manage), s.exportProject)
	once("POST /projects/import", ruleCan(access.CreateProjects), s.importProject)
	h("GET /projects/{id}/states", ruleOn(access.Project, access.Read), s.codeStates)
	h("GET /projects/{id}/states/{commit}", ruleOn(access.Project, access.Read), s.lookBack)
	once("POST /projects/{id}/go-back", ruleOn(access.Project, access.Manage), s.goBack)
	h("GET /projects/{id}/memory", ruleOn(access.Project, access.Read), s.projectMemory)
	h("POST /projects/{id}/memory", ruleOn(access.Project, access.Use), s.writeProjectMemory)
	h("GET /projects/{id}/chat", ruleOn(access.Project, access.Use), s.projectChat)
	h("POST /projects/{id}/chat", ruleOn(access.Project, access.Use), s.askProjectChat)
	h("DELETE /projects/{id}/chat", ruleOn(access.Project, access.Use), s.clearProjectChat)
	h("GET /projects/{id}/chat/answer", ruleOn(access.Project, access.Use), s.followProjectChat)
	h("GET /projects/{id}/chat/files/{name}", ruleOn(access.Project, access.Use), s.projectChatFile)
	h("DELETE /projects/{id}/chat/answer", ruleOn(access.Project, access.Use), s.stopProjectChat)
	h("POST /projects/{id}/resync", ruleOn(access.Project, access.Use), s.resyncProject)
	h("GET /projects/{id}/onward", ruleOn(access.Project, access.Read), s.getOnward)
	h("PUT /projects/{id}/onward", ruleOn(access.Project, access.Manage), s.putOnward)
	h("PUT /projects/{id}/onward/direction", ruleOn(access.Project, access.Use), s.putOnwardDirection)
	h("POST /projects/{id}/onward/needs", ruleOn(access.Project, access.Use), s.putOnwardNeed)
	h("PUT /projects/{id}/onward/needs/{need}", ruleOn(access.Project, access.Use), s.putOnwardNeed)
	h("POST /projects/{id}/onward/look", ruleOn(access.Project, access.Use), s.lookAgainOnward)
	h("POST /projects/{id}/onward/ideas/{idea}/refuse", ruleOn(access.Project, access.Use), s.refuseOwnIdea)
	h("POST /projects/{id}/onward/ideas/{idea}/undo", ruleOn(access.Project, access.Use), s.undoOwnIdea)
	h("POST /projects/{id}/onward/ideas/{idea}/allow", ruleOn(access.Project, access.Use), s.allowOwnIdea)
	h("GET /projects/{id}/icon", ruleOn(access.Project, access.Read), s.projectIcon)
	h("GET /projects/{id}/audience", ruleOn(access.Project, access.Read), s.projectAudience)
	h("GET /audiences/{id}", ruleOpen, s.audience)
	h("GET /pull-requests", ruleOpen, s.listPullRequests)
	h("GET /deliveries", ruleOpen, s.listDeliveries)

	h("GET /sessions", ruleOpen, s.listSessions)
	h("POST /sessions", ruleOpen, s.startSession)
	h("GET /disk", ruleOpen, s.getDisk)
	h("GET /trouble", ruleCan(access.ManageInstance), s.listTrouble)
	h("PUT /disk", ruleCan(access.ManageSettings), s.putDisk)
	h("GET /disk/usage", ruleCan(access.ManageInstance), s.getDiskUsage)
	h("POST /disk/clean", ruleCan(access.ManageInstance), s.cleanDisk)
	h("GET /disk/work", ruleCan(access.ManageInstance), s.getDiskWork)
	h("POST /disk/move", ruleCan(access.ManageInstance), s.moveOnDisk)
	h("POST /disk/free", ruleCan(access.ManageInstance), s.freeDisk)
	h("GET /disk/sessions/{id}", ruleCan(access.ManageInstance), s.getSessionFiles)
	h("POST /disk/sessions/{id}/remove", ruleCan(access.ManageInstance), s.removeSessionFiles)
	h("GET /disk/sessions/{id}/room", ruleCan(access.ManageInstance), s.getSessionRoom)
	h("POST /disk/sessions/{id}/room", ruleCan(access.ManageInstance), s.makeSessionRoom)
	h("GET /sessions/cleanup", ruleOpen, s.getCleanup)
	h("PUT /sessions/cleanup", ruleCan(access.ManageSettings), s.putCleanup)
	h("GET /sessions/follow-ups", ruleOpen, s.getFollowUps)
	h("PUT /sessions/follow-ups", ruleCan(access.ManageSettings), s.putFollowUps)
	h("GET /sessions/{id}", ruleSession(access.Read), s.getSession)
	h("DELETE /sessions/{id}", ruleSession(access.Use), s.deleteSession)
	h("GET /sessions/{id}/events", ruleSession(access.Read), s.sessionEvents)
	h("POST /sessions/{id}/messages", ruleSession(access.Use), s.sendMessage)
	h("DELETE /sessions/{id}/queue/{messageID}", ruleSession(access.Use), s.cancelQueued)
	h("PUT /sessions/{id}/queue/{messageID}", ruleSession(access.Use), s.prioritizeQueued)
	h("POST /sessions/{id}/asides", ruleSession(access.Use), s.askAside)
	h("DELETE /sessions/{id}/asides/{asideID}", ruleSession(access.Use), s.closeAside)
	h("POST /sessions/{id}/files", ruleSession(access.Use), s.addSessionFile)
	once("POST /sessions/{id}/files/{upload}", ruleSession(access.Use), s.addUploadedFile)
	once("POST /sessions/{id}/interrupt", ruleSession(access.Use), s.interruptSession)
	h("GET /sessions/{id}/auto-resume", ruleSession(access.Read), s.getAutoResume)
	h("PUT /sessions/{id}/auto-resume", ruleSession(access.Use), s.setAutoResume)
	h("POST /sessions/{id}/pause", ruleSession(access.Use), s.pauseSession)
	h("POST /sessions/{id}/resume", ruleSession(access.Use), s.resumeSession)
	once("POST /sessions/{id}/close", ruleSession(access.Use), s.closeSession)
	h("POST /sessions/{id}/handoff", ruleSession(access.Use), s.handoffSession)
	h("GET /sessions/{id}/free-account", ruleSession(access.Use), s.freeAccount)
	once("POST /sessions/{id}/move", ruleSession(access.Use), s.moveSession)
	once("POST /sessions/{id}/ship", ruleSession(access.Use), s.shipSession)
	once("POST /sessions/{id}/pr", ruleSession(access.Use), s.openPR)
	h("GET /sessions/{id}/jobs", ruleSession(access.Read), s.sessionJobs)
	h("GET /sessions/{id}/checkout", ruleSession(access.Read), s.sessionCheckout)
	once("POST /sessions/{id}/sync", ruleSession(access.Use), s.syncSession)
	h("GET /sessions/{id}/artifacts", ruleSession(access.Read), s.sessionArtifacts)
	h("GET /sessions/{id}/artifacts/{name}", ruleSession(access.Read), s.downloadArtifact)
	h("GET /sessions/{id}/terminal", ruleSession(access.Use), s.sessionTerminal)

	h("GET /questions", ruleOpen, s.listQuestions)
	h("POST /questions/{id}/answer", ruleQuestion(access.Use), s.answerQuestion)
	h("POST /questions/{id}/pass", ruleQuestion(access.Use), s.passQuestion)
	h("GET /questions/{id}/people", ruleQuestion(access.Use), s.questionPeople)
	h("GET /questions/{id}/images/{name}", ruleQuestion(access.Read), s.questionImage)
	// What is attached before there is a session for it: everybody's own.
	h("POST /attachments", ruleOpen, s.addAttachment)
	h("DELETE /attachments/{id}", ruleOpen, s.discardAttachment)
	once("POST /attachments/uploads", ruleOpen, s.beginUpload)
	h("GET /attachments/uploads/{id}", ruleOpen, s.uploadState)
	h("PUT /attachments/uploads/{id}", ruleOpen, s.continueUpload)
	h("GET /ideas", ruleOpen, s.listIdeas)
	h("POST /ideas", ruleOpen, s.addIdea)
	h("GET /ideas/auto", ruleOpen, s.getAutoIdeas)
	h("PUT /ideas/auto", ruleCan(access.ManageSettings), s.putAutoIdeas)
	h("GET /ideas/{id}/files/{name}", ruleIdea(access.Read), s.ideaFile)
	h("PUT /ideas/{id}", ruleIdea(access.Use), s.editIdea)
	h("DELETE /ideas/{id}", ruleIdea(access.Use), s.removeIdea)
	h("POST /ideas/{id}/editing", ruleIdea(access.Use), s.editingIdea)
	h("POST /ideas/{id}/hold", ruleIdea(access.Use), s.holdIdea)
	h("POST /ideas/{id}/done", ruleIdea(access.Use), s.finishIdea)
	h("POST /ideas/{id}/start", ruleIdea(access.Use), s.startIdea)
	h("POST /ideas/{id}/move", ruleIdea(access.Use), s.moveIdea)
	h("PUT /ideas/{id}/priority", ruleIdea(access.Use), s.prioritizeIdea)

	h("GET /accounts", ruleOpen, s.listAccounts)
	once("POST /accounts", ruleCan(access.AddAccounts), s.addAccount)
	h("GET /accounts/at-limit", ruleOpen, s.getAtLimit)
	h("PUT /accounts/at-limit", ruleCan(access.ManageSettings), s.putAtLimit)
	h("DELETE /accounts/{id}", ruleOn(access.Account, access.Manage), s.removeAccount)
	h("POST /accounts/{id}/disabled", ruleOn(access.Account, access.Manage), s.setAccountDisabled)
	h("GET /accounts/{id}/login", ruleOn(access.Account, access.Manage), s.accountLogin)
	h("POST /accounts/{id}/keep-window", ruleOn(access.Account, access.Manage), s.setKeepWindow)
	h("POST /accounts/{id}/headroom", ruleOn(access.Account, access.Manage), s.setHeadroom)
	h("POST /accounts/{id}/size", ruleOn(access.Account, access.Manage), s.setAccountSize)
	h("POST /accounts/{id}/check", ruleOn(access.Account, access.Use), s.checkAccount)
	h("GET /agents", ruleOpen, s.listAgents)

	h("GET /nodes", ruleOpen, s.listNodes)
	h("POST /nodes/enrol-token", ruleCan(access.EnrolNodes), s.enrolToken)
	h("GET /nodes/{id}", ruleOn(access.Node, access.Use), s.getNode)
	h("DELETE /nodes/{id}", ruleOn(access.Node, access.Manage), s.removeNode)
	h("PUT /nodes/{id}/name", ruleOn(access.Node, access.Manage), s.renameNode)
	h("PUT /nodes/{id}/limits", ruleOn(access.Node, access.Manage), s.setNodeLimits)
	h("GET /nodes/{id}/screenshot", ruleOn(access.Node, access.Manage), s.nodeScreenshot)
	once("POST /nodes/{id}/screen", ruleOn(access.Node, access.Manage), s.openScreen)
	h("GET /jobs/{id}", ruleJob(access.Read), s.getJob)
	h("GET /jobs/{id}/logs", ruleJob(access.Read), s.jobLogs)
	once("POST /jobs/{id}/cancel", ruleJob(access.Use), s.cancelJob)

	// GET /previews/{id}/open is not here: it is a page navigation with its
	// own request checks, routed in serveAPI.
	h("GET /previews", ruleOpen, s.listPreviews)
	h("DELETE /previews/{id}", rulePreview(access.Use), s.deletePreview)

	// It uses the keys below, so it takes the same right.
	h("GET /machines", ruleCan(access.ManageInstance), s.listMachines)
	once("POST /machines", ruleCan(access.ManageInstance), s.installMachine)
	h("POST /machines/look", ruleCan(access.ManageInstance), s.lookAtMachine)
	h("DELETE /machines/{id}", ruleCan(access.ManageInstance), s.removeMachineInstall)
	h("GET /machines/{id}/logs", ruleCan(access.ManageInstance), s.machineLogs)
	h("GET /clusters", ruleCan(access.ManageInstance), s.listClusters)
	once("POST /clusters", ruleCan(access.ManageInstance), s.createCluster)
	h("PUT /clusters/{id}", ruleCan(access.ManageInstance), s.renameCluster)
	h("PUT /clusters/{id}/domain", ruleCan(access.ManageInstance), s.setClusterDomain)
	h("PUT /clusters/{id}/dns", ruleCan(access.ManageInstance), s.setClusterDNS)
	h("DELETE /clusters/{id}", ruleCan(access.ManageInstance), s.deleteCluster)
	h("PUT /clusters/{id}/projects/{project}/secrets", ruleCan(access.ManageInstance), s.setSecrets)
	h("DELETE /clusters/{id}/projects/{project}/secrets/{name}", ruleCan(access.ManageInstance), s.deleteSecret)
	h("GET /clusters/{id}/dns", ruleCan(access.ManageInstance), s.clusterDNS)
	h("GET /clusters/{id}/audit", ruleCan(access.ManageInstance), s.clusterAudit)
	once("POST /clusters/{id}/machines", ruleCan(access.ManageInstance), s.joinCluster)
	h("POST /clusters/machines/{id}/drain", ruleCan(access.ManageInstance), s.drainMachine)
	once("POST /clusters/machines/{id}/updates", ruleCan(access.ManageInstance), s.setUpUpdates)
	h("DELETE /clusters/machines/{id}", ruleCan(access.ManageInstance), s.removeMachine)
	h("POST /clusters/services/{id}/publish", ruleCan(access.ManageInstance), s.publishService)
	h("PUT /clusters/services/{id}/failover", ruleCan(access.ManageInstance), s.setFailover)
	h("POST /clusters/services/{id}/check", ruleCan(access.ManageInstance), s.checkDomain)
	once("POST /clusters/services/{id}/certificate", ruleCan(access.ManageInstance), s.reissueCertificate)
	h("DELETE /clusters/services/{id}", ruleCan(access.ManageInstance), s.removeService)
	h("DELETE /clusters/leftovers/{id}", ruleCan(access.ManageInstance), s.deleteLeftover)
	h("POST /clusters/services/{id}/move", ruleCan(access.ManageInstance), s.moveService)
	h("GET /clusters/services/{id}/logs", ruleCan(access.ManageInstance), s.serviceLogs)
	h("GET /clusters/services/{id}/snapshots", ruleCan(access.ManageInstance), s.serviceSnapshots)
	h("POST /clusters/services/{id}/restore", ruleCan(access.ManageInstance), s.restoreService)
	h("GET /deploy/keys", ruleCan(access.ManageInstance), s.listDeployKeys)
	once("POST /deploy/keys", ruleCan(access.ManageInstance), s.generateDeployKey)
	once("POST /deploy/keys/import", ruleCan(access.ManageInstance), s.importDeployKey)
	h("DELETE /deploy/keys/{id}", ruleCan(access.ManageInstance), s.deleteDeployKey)
	h("GET /deployments", ruleCan(access.ManageInstance), s.listDeployments)
	h("POST /deployments", ruleCan(access.ManageInstance), s.startDeployment)
	h("POST /deployments/rollback", ruleCan(access.ManageInstance), s.rollbackDeployment)
	h("GET /deployments/{id}", ruleCan(access.ManageInstance), s.getDeployment)
	once("POST /deployments/{id}/cancel", ruleCan(access.ManageInstance), s.cancelDeployment)
	h("GET /deployments/{id}/logs", ruleCan(access.ManageInstance), s.deploymentLogs)
	h("GET /backups", ruleCan(access.ManageInstance), s.listBackups)
	h("POST /backups", ruleCan(access.ManageInstance), s.startBackup)

	h("GET /events", ruleOpen, s.handleEvents)

	h("GET /push/key", ruleOpen, s.push.handleKey)
	h("POST /push/subscribe", ruleOpen, s.push.handleSubscribe)
	h("POST /push/unsubscribe", ruleOpen, s.push.handleUnsubscribe)
	s.apiMux = m
}

// queryLimit reads ?limit=. Absent is 0, which the core interfaces read as
// "their default".
func queryLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		httpError(w, http.StatusBadRequest, "limit must be a positive integer")
		return 0, false
	}
	return min(n, maxListLimit), true
}

// --------------------------------------------------------------------- meta

// offeredProviders is what the UI lists when an account or session is
// created. gemini is still accepted by the API (existing accounts), but its
// CLI was replaced by antigravity for personal subscriptions.
var offeredProviders = []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	// Read per request: the owner adds profiles without a restart. A failure
	// must not take the whole of /meta, which the UI needs to start, down.
	audiences := []core.AudienceProfile{}
	if s.deps.Audiences != nil {
		if v, err := s.deps.Audiences(r.Context()); err != nil {
			s.log.Warn("api: audience profiles could not be listed", "err", err)
		} else if v != nil {
			audiences = v
		}
	}
	// Only for those who can create a repository there.
	owners := []string{}
	if currentUser(r).Can(access.CreateProjects) {
		owners = s.githubOwners()
	}
	backups := s.backupSummary(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"github_owners":     owners,
		"audiences":         audiences,
		"ai_traces":         []string{core.AITracesHidden, core.AITracesVisible},
		"delivery":          []string{core.DeliveryPush, core.DeliveryPullRequest},
		"version":           s.version,
		"providers":         offeredProviders,
		"agent_features":    core.CompareAgents(),
		"preview_domain":    s.cfg.PreviewDomain,
		"node_url":          s.cfg.NodeURL,
		"backup_configured": allOn(backups),
		"backups":           backups,
		"github_configured": s.githubConfigured(),
		"discord_enabled":   s.cfg.Discord.TokenFile != "",
		"upload_max_bytes":  attach.DefaultLimits.Size,
		"reauth_seconds":    int(reauthWindow.Seconds()),
	})
}

// ----------------------------------------------------------------- projects

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Projects.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	v = keep(v, func(p core.Project) bool { return sees(p.ID) })
	writeJSON(w, http.StatusOK, s.withIcons(r.Context(), v))
}

// errExistingRepo: a repository is read with the installation's GitHub access,
// which reaches more than its members may see. Only who sees every project
// anyway may name one.
var errExistingRepo = fmt.Errorf("%w: only an administrator or maintainer can open an existing GitHub repository. Ask one to create the project and share it with you to work in, or to link the repository to your project", core.ErrForbidden)

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var in core.CreateProject
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		httpError(w, http.StatusBadRequest, "name is required")
		return
	}
	var err error
	if in.Name, err = core.ProjectName(in.Name); err != nil {
		s.writeErr(w, r, err)
		return
	}
	// A new repository cannot be an existing one: GitHub refuses the name.
	if strings.TrimSpace(in.GitHubRepo) != "" && !currentUser(r).Everything() {
		s.writeErr(w, r, errExistingRepo)
		return
	}
	if in.DefaultAgent != "" && !knownAgent(in.DefaultAgent) {
		httpError(w, http.StatusBadRequest, "unknown agent "+strconv.Quote(string(in.DefaultAgent)))
		return
	}
	for _, id := range in.Accounts {
		if !s.allow(w, r, access.Account, id, access.Use) {
			return
		}
	}
	ctx := r.Context()
	if in.Isolated {
		ctx = core.WithAccountFilter(ctx, core.Project{Isolated: true, Accounts: in.Accounts}.AllowsAccount)
	}
	if err := s.screen(ctx, core.GuardProject, "", "", in.Name); err != nil {
		s.writeErr(w, r, err)
		return
	}
	p, err := s.deps.Projects.Create(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.own(r, access.Project, p.ID)
	writeJSON(w, http.StatusOK, s.withIcon(r.Context(), p))
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.deps.Projects.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.withIcon(r.Context(), p))
}

func (s *Server) archiveProject(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Projects.Archive(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// deleteProject deletes the project for good, except on GitHub. DELETE on the
// project itself archives it.
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	if s.deps.DeleteProject == nil {
		missing(w, "deleting projects")
		return
	}
	var in struct {
		Confirm string `json:"confirm"` // the project's slug
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	p, err := s.deps.Projects.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if in.Confirm == "" || in.Confirm != p.Slug {
		httpError(w, http.StatusBadRequest, "confirm must be the project's short name, "+strconv.Quote(p.Slug))
		return
	}
	if !s.requireFresh(w, r) {
		return
	}
	// Deleted and made again from its repository it would have another owner.
	if err := s.ownerOnly(r, p.ID, "delete it"); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.noteDeleting(r)
	out, err := s.deps.DeleteProject(r.Context(), p.ID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	if s.deps.UpdateProject == nil {
		missing(w, "changing project settings")
		return
	}
	var in core.UpdateProject
	if !readJSON(w, r, &in, false) {
		return
	}
	if err := s.forAgents(r, in); err != nil {
		s.writeErr(w, r, err)
		return
	}
	// The projects service validates every field (core.ErrInvalid is 400)
	// and changes nothing when one is refused.
	if in.AccountID != nil && *in.AccountID != "" && !s.allow(w, r, access.Account, *in.AccountID, access.Use) {
		return
	}
	if in.Accounts != nil {
		before, err := s.deps.Projects.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		for _, id := range *in.Accounts {
			// Those that somebody else put on the list may stay.
			if !slices.Contains(before.Accounts, id) && !s.allow(w, r, access.Account, id, access.Use) {
				return
			}
		}
	}
	if in.Name != nil {
		before, err := s.deps.Projects.Get(r.Context(), r.PathValue("id"))
		if err == nil && strings.TrimSpace(*in.Name) != before.Name {
			var name string
			if name, err = core.ProjectName(*in.Name); err == nil {
				err = s.screen(r.Context(), core.GuardProject, before.ID, "", name)
			}
		}
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	p, err := s.deps.UpdateProject(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.withIcon(r.Context(), p))
}

// forAgents refuses a change of what shapes the work of every session, the
// owner's too, unless the owner or somebody they trust makes it.
func (s *Server) forAgents(r *http.Request, in core.UpdateProject) error {
	p, err := s.deps.Projects.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	differs := func(to *string, is string) bool { return to != nil && strings.TrimSpace(*to) != is }
	if differs(in.Name, p.Name) || differs(in.Audience, p.Audience) || differs(in.Delivery, p.Delivery) || differs(in.AITraces, p.AITraces) {
		return s.approvals.ByHand(r.Context(), p.ID)
	}
	return nil
}

// setRepository links the project to another GitHub repository.
func (s *Server) setRepository(w http.ResponseWriter, r *http.Request) {
	if s.deps.SetRepository == nil {
		missing(w, "changing a project's repository")
		return
	}
	if !s.requireFresh(w, r) {
		return
	}
	var in struct {
		GitHubRepo string `json:"github_repo"`
		Create     bool   `json:"create"` // a new private one
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if !in.Create && !currentUser(r).Everything() {
		s.writeErr(w, r, errExistingRepo)
		return
	}
	set := s.deps.SetRepository
	if in.Create {
		if set = s.deps.CreateRepository; set == nil {
			missing(w, "creating a repository")
			return
		}
	}
	id := r.PathValue("id")
	p, err := set(r.Context(), id, in.GitHubRepo)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: project repository changed", "project", id, "repository", p.GitHubRepo, "by", currentUser(r).ID)
	writeJSON(w, http.StatusOK, s.withIcon(r.Context(), p))
}

// codeStates lists the states of the project's default branch, newest first.
func (s *Server) codeStates(w http.ResponseWriter, r *http.Request) {
	if s.deps.CodeStates == nil {
		missing(w, "going back to an earlier state")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.deps.CodeStates(r.Context(), r.PathValue("id"), r.URL.Query().Get("before"), limit)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// lookBack says what goBack would do.
func (s *Server) lookBack(w http.ResponseWriter, r *http.Request) {
	if s.deps.LookBack == nil {
		missing(w, "going back to an earlier state")
		return
	}
	look, err := s.deps.LookBack(r.Context(), r.PathValue("id"), r.PathValue("commit"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, look)
}

// goBack brings an earlier state of the code back as a new commit. It takes no
// fresh passkey confirmation: nothing is lost, and going forward again works
// the same way.
func (s *Server) goBack(w http.ResponseWriter, r *http.Request) {
	if s.deps.GoBack == nil {
		missing(w, "going back to an earlier state")
		return
	}
	var in struct {
		Commit string `json:"commit"`
		Tip    string `json:"tip"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	id := r.PathValue("id")
	d, err := s.deps.GoBack(r.Context(), id, in.Commit, in.Tip)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: project went back to an earlier state", "project", id, "to", in.Commit, "commit", d.Commit, "by", currentUser(r).ID)
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) audienceCall(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, id string) (core.AudienceProfile, string, error)) {
	if fn == nil {
		missing(w, "audience profiles")
		return
	}
	profile, text, err := fn(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": profile, "instructions": text})
}

func (s *Server) projectAudience(w http.ResponseWriter, r *http.Request) {
	s.audienceCall(w, r, s.deps.AudienceInstructions)
}

func (s *Server) audience(w http.ResponseWriter, r *http.Request) {
	s.audienceCall(w, r, s.deps.Audience)
}

func (s *Server) projectMemory(w http.ResponseWriter, r *http.Request) {
	m, err := s.deps.Projects.Memory(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) listPullRequests(w http.ResponseWriter, r *http.Request) {
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	v, err := s.deps.Projects.PullRequests(r.Context(), r.URL.Query().Get("project"), limit)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	writeJSON(w, http.StatusOK, keep(v, func(p core.PullRequestOpened) bool { return sees(p.ProjectID) }))
}

// ----------------------------------------------------------------- sessions

func knownAgent(a core.AgentKind) bool {
	switch a {
	case core.AgentClaude, core.AgentCodex, core.AgentGemini, core.AgentAntigravity:
		return true
	}
	return false
}

// The methods *session.Manager has beyond core.Sessions.
type (
	queueCanceller interface {
		CancelQueued(ctx context.Context, sessionID, messageID string) error
	}
	queuePrioritizer interface {
		PrioritizeQueued(ctx context.Context, sessionID, messageID string, p core.Priority) error
	}
	pauser interface {
		Pause(ctx context.Context, sessionID string) error
		Resume(ctx context.Context, sessionID string) error
	}
	autoResumer interface {
		SetAutoResume(ctx context.Context, sessionID string, on bool) error
		AutoResume(ctx context.Context, sessionID string) (bool, error)
	}
	windowKeeper interface {
		SetKeepWindow(ctx context.Context, accountID string, on bool) error
	}
	nowSender interface {
		SendNow(ctx context.Context, sessionID, text string) error
	}
	fileAdder interface {
		AddFile(ctx context.Context, sessionID, name string, r io.Reader) (path string, err error)
	}
	asider interface {
		Aside(ctx context.Context, sessionID, asideID, question string, files []core.InFile, emit func(core.AsideEvent)) error
		CloseAside(ctx context.Context, sessionID, asideID string) error
	}
	sessionDeleter interface {
		Delete(ctx context.Context, sessionID string) error
	}
)

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Sessions.List(r.Context(), r.URL.Query().Get("project"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	writeJSON(w, http.StatusOK, s.eachWithFor(r.Context(), keep(v, func(x core.Session) bool { return sees(x.ProjectID) })))
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		core.StartSession
		Files []string `json:"files"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.ProjectID == "" {
		httpError(w, http.StatusBadRequest, "project_id is required")
		return
	}
	if in.Agent != "" && !knownAgent(in.Agent) {
		httpError(w, http.StatusBadRequest, "unknown agent "+strconv.Quote(string(in.Agent)))
		return
	}
	// model and effort end up on the agent CLI's command line. They are
	// passed as single arguments, never through a shell; the length bound
	// and the ban on control characters keep nonsense out of process lists.
	if !validOption(in.Model) || !validOption(in.Effort) {
		httpError(w, http.StatusBadRequest, "model and effort must be short single-line texts")
		return
	}
	if !s.allow(w, r, access.Project, in.ProjectID, access.Use) {
		return
	}
	if in.AccountID != "" && !s.allow(w, r, access.Account, in.AccountID, access.Use) {
		return
	}
	if err := s.sandboxed(currentUser(r)); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if q, ok := s.deps.Sessions.(requestedSession); ok {
		// Before its files, which may be gone from where they waited.
		if sess, ok := q.Requested(r.Context()); ok && s.allow(w, r, access.Project, sess.ProjectID, access.Use) {
			s.bind(r, sess.ID)
			writeJSON(w, http.StatusOK, sess)
			return
		}
	}
	files, ok := s.takeFiles(w, r, in.Files)
	if !ok {
		return
	}
	in.StartSession.Files = files
	sess, err := s.deps.Sessions.Start(r.Context(), in.StartSession)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.bind(r, sess.ID)
	writeJSON(w, http.StatusOK, sess)
}

// requestedSession (Sessions) knows the session a request that is sent again
// has started.
type requestedSession interface {
	Requested(ctx context.Context) (core.Session, bool)
}

func validOption(v string) bool {
	if len(v) > 100 || !utf8.ValidString(v) || strings.HasPrefix(v, "-") {
		return false
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.withFor(r.Context(), sess))
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sess, err := s.deps.Sessions.Get(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if sess.State != core.SessionClosed {
		httpError(w, http.StatusConflict, "only a closed session can be deleted; close it first")
		return
	}
	if d, ok := s.deps.Sessions.(sessionDeleter); ok {
		err = d.Delete(r.Context(), sess.ID)
	} else {
		err = s.deps.Store.DeleteSession(r.Context(), sess.ID)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.access.ForgetSession(r.Context(), sess.ID)
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) sessionEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := r.PathValue("id")
	num := func(name string, min int64) (int64, bool) {
		n, err := strconv.ParseInt(q.Get(name), 10, 64)
		if err != nil || n < min {
			httpError(w, http.StatusBadRequest, name+" must be an integer of at least "+strconv.FormatInt(min, 10))
			return 0, false
		}
		return n, true
	}

	if q.Has("tail") {
		if q.Has("after") || q.Has("limit") {
			httpError(w, http.StatusBadRequest, "tail cannot be combined with after or limit")
			return
		}
		n, ok := num("tail", 1)
		if !ok {
			return
		}
		var before int64
		if q.Has("before") {
			if before, ok = num("before", 1); !ok {
				return
			}
		}
		// The store answers an unknown session with an empty list; the
		// route promises 404.
		if _, err := s.deps.Sessions.Get(r.Context(), id); err != nil {
			s.writeErr(w, r, err)
			return
		}
		v, err := s.deps.Store.TailEvents(r.Context(), id, before, int(min(n, maxEventLimit)))
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, list(v))
		return
	}
	if q.Has("before") {
		httpError(w, http.StatusBadRequest, "before needs tail")
		return
	}

	var after int64
	limit := int64(defaultEventLimit)
	var ok bool
	if q.Get("after") != "" {
		if after, ok = num("after", 0); !ok {
			return
		}
	}
	if q.Get("limit") != "" {
		if limit, ok = num("limit", 1); !ok {
			return
		}
	}
	v, err := s.deps.Sessions.Events(r.Context(), id, after, int(min(limit, maxEventLimit)))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
		Now  bool   `json:"now"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, "text is required")
		return
	}
	var err error
	if in.Now {
		sn, ok := s.deps.Sessions.(nowSender)
		if !ok {
			missing(w, "sending a message into the running turn")
			return
		}
		err = sn.SendNow(r.Context(), r.PathValue("id"), in.Text)
	} else {
		err = s.deps.Sessions.Send(r.Context(), r.PathValue("id"), in.Text)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// askAside puts a side question to a branch of the session's conversation
// and streams the answer as one JSON object per line (core.AsideEvent).
// A question that cannot be asked at all is an ordinary error response; once
// the stream has begun, a failure is its last line. The client ending the
// request stops the answer.
func (s *Server) askAside(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text  string   `json:"text"`
		Aside string   `json:"aside"`
		Files []string `json:"files"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, "text is required")
		return
	}
	a, ok := s.deps.Sessions.(asider)
	if !ok {
		missing(w, "side questions")
		return
	}
	files, ok := s.takeFiles(w, r, in.Files)
	if !ok {
		return
	}
	s.streamAnswer(w, r, func(emit func(core.AsideEvent)) error {
		return a.Aside(r.Context(), r.PathValue("id"), in.Aside, in.Text, files, emit)
	})
}

// streamAnswer sends what answer emits as one JSON object per line.
func (s *Server) streamAnswer(w http.ResponseWriter, r *http.Request, answer func(emit func(core.AsideEvent)) error) {
	out := newLogStream(w)
	enc := json.NewEncoder(out)
	err := answer(func(e core.AsideEvent) { _ = enc.Encode(e) })
	switch {
	case err == nil || r.Context().Err() != nil:
	case errors.Is(err, core.ErrRestarting) && out.started:
		// A stream that ends without {done} or {error} is picked up again.
	case !out.started:
		s.writeErr(w, r, err)
	default:
		_ = enc.Encode(core.AsideEvent{Error: err.Error()})
	}
}

func (s *Server) closeAside(w http.ResponseWriter, r *http.Request) {
	a, ok := s.deps.Sessions.(asider)
	if !ok {
		missing(w, "side questions")
		return
	}
	if err := a.CloseAside(r.Context(), r.PathValue("id"), r.PathValue("asideID")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) cancelQueued(w http.ResponseWriter, r *http.Request) {
	qc, ok := s.deps.Sessions.(queueCanceller)
	if !ok {
		missing(w, "cancelling a queued message")
		return
	}
	if err := qc.CancelQueued(r.Context(), r.PathValue("id"), r.PathValue("messageID")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// readPriority reads {"priority": "high" | "" | "low"}; "normal" is "".
func readPriority(w http.ResponseWriter, r *http.Request) (core.Priority, bool) {
	var in struct {
		Priority *core.Priority `json:"priority"`
	}
	if !readJSON(w, r, &in, false) {
		return "", false
	}
	if in.Priority != nil && *in.Priority == "normal" {
		*in.Priority = core.PriorityNormal
	}
	if in.Priority == nil || !in.Priority.Valid() {
		httpError(w, http.StatusBadRequest, "priority must be high, normal or low")
		return "", false
	}
	return *in.Priority, true
}

func (s *Server) prioritizeQueued(w http.ResponseWriter, r *http.Request) {
	qp, ok := s.deps.Sessions.(queuePrioritizer)
	if !ok {
		missing(w, "changing the priority of a queued message")
		return
	}
	p, ok := readPriority(w, r)
	if !ok {
		return
	}
	if err := qp.PrioritizeQueued(r.Context(), r.PathValue("id"), r.PathValue("messageID"), p); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// validFileName accepts a plain file name: no directories, nothing a
// terminal or a file system would treat specially.
func validFileName(name string) bool {
	if name == "" || len(name) > 255 || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' {
			return false
		}
	}
	return true
}

// countingReader records how much was read and why reading stopped, so the
// handler can tell "upload too large" from a failure of the receiver.
type countingReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && err != io.EOF {
		c.err = err
	}
	return n, err
}

// readUpload hands put the one file of an upload, which is either the raw
// request body with ?name=, or the first file part of a multipart form. It
// returns the file's name and size; ok is false when it answered already.
func (s *Server) readUpload(w http.ResponseWriter, r *http.Request, put func(name string, src io.Reader) error) (name string, size int64, ok bool) {
	name = r.URL.Query().Get("name")
	var body io.Reader = r.Body
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		mr, err := r.MultipartReader()
		if err != nil {
			httpError(w, http.StatusBadRequest, "invalid multipart body: "+err.Error())
			return "", 0, false
		}
		for {
			part, err := mr.NextPart()
			if err != nil {
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					httpError(w, http.StatusRequestEntityTooLarge, "file too large")
					return "", 0, false
				}
				httpError(w, http.StatusBadRequest, "the multipart body has no file part")
				return "", 0, false
			}
			if part.FileName() == "" {
				continue
			}
			if name == "" {
				name = part.FileName()
			}
			body = part
			break
		}
	}
	if !validFileName(name) {
		httpError(w, http.StatusBadRequest, "name must be a plain file name (query parameter name, or the file name of the multipart part)")
		return "", 0, false
	}
	cr := &countingReader{r: body}
	if err := put(name, cr); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(cr.err, &tooBig) {
			httpError(w, http.StatusRequestEntityTooLarge, "file too large")
			return "", 0, false
		}
		s.writeErr(w, r, err)
		return "", 0, false
	}
	return name, cr.n, true
}

// addSessionFile takes one file for the agent of a session.
func (s *Server) addSessionFile(w http.ResponseWriter, r *http.Request) {
	fa, ok := s.deps.Sessions.(fileAdder)
	if !ok {
		missing(w, "adding files to a session")
		return
	}
	var path string
	name, size, ok := s.readUpload(w, r, func(name string, src io.Reader) (err error) {
		path, err = fa.AddFile(r.Context(), r.PathValue("id"), name, src)
		return err
	})
	if ok {
		writeJSON(w, http.StatusOK, map[string]any{"path": path, "name": name, "size": size})
	}
}

func (s *Server) interruptSession(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Sessions.Interrupt(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// onOff is the body and the answer of the routes that are one switch.
type onOff struct {
	On *bool `json:"on"`
}

func readOnOff(w http.ResponseWriter, r *http.Request) (on, ok bool) {
	var in onOff
	if !readJSON(w, r, &in, false) {
		return false, false
	}
	if in.On == nil {
		httpError(w, http.StatusBadRequest, "on is required")
		return false, false
	}
	return *in.On, true
}

// getAutoResume says whether the session continues by itself after a usage
// limit.
func (s *Server) getAutoResume(w http.ResponseWriter, r *http.Request) {
	a, ok := s.deps.Sessions.(autoResumer)
	if !ok {
		missing(w, "continuing after a usage limit")
		return
	}
	on, err := a.AutoResume(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, onOff{On: &on})
}

func (s *Server) setAutoResume(w http.ResponseWriter, r *http.Request) {
	a, ok := s.deps.Sessions.(autoResumer)
	if !ok {
		missing(w, "continuing after a usage limit")
		return
	}
	on, ok := readOnOff(w, r)
	if !ok {
		return
	}
	if err := a.SetAutoResume(r.Context(), r.PathValue("id"), on); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// pauseSession answers when the pause is under way; the session's state
// becomes "paused" once the agent has written down its status.
func (s *Server) pauseSession(w http.ResponseWriter, r *http.Request) {
	p, ok := s.deps.Sessions.(pauser)
	if !ok {
		missing(w, "pausing a session")
		return
	}
	if err := p.Pause(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) resumeSession(w http.ResponseWriter, r *http.Request) {
	p, ok := s.deps.Sessions.(pauser)
	if !ok {
		missing(w, "resuming a session")
		return
	}
	if err := p.Resume(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	if err := s.closeOnce(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) handoffSession(w http.ResponseWriter, r *http.Request) {
	var in core.HandoffTarget
	if !readJSON(w, r, &in, false) {
		return
	}
	in.Model, in.Effort, in.Check = strings.TrimSpace(in.Model), strings.TrimSpace(in.Effort), ""
	if in.AccountID == "" && in.Model == "" && in.Effort == "" {
		httpError(w, http.StatusBadRequest, "account_id, model or effort is required")
		return
	}
	if !validOption(in.Model) || !validOption(in.Effort) {
		httpError(w, http.StatusBadRequest, "model and effort must be short single-line texts")
		return
	}
	if in.AccountID != "" && !s.allow(w, r, access.Account, in.AccountID, access.Use) {
		return
	}
	sess, err := s.deps.Sessions.Handoff(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.bind(r, sess.ID)
	writeJSON(w, http.StatusOK, sess)
}

// shipResult is the answer of POST /sessions/{id}/ship (and of /pr, its
// older name): the delivery, and for a pull request its number and title at
// the top level as well, where /pr always had them.
type shipResult struct {
	core.Delivery
	Number int    `json:"number,omitempty"`
	Title  string `json:"title,omitempty"`
}

func (s *Server) openPR(w http.ResponseWriter, r *http.Request)      { s.ship(w, r, true) }
func (s *Server) shipSession(w http.ResponseWriter, r *http.Request) { s.ship(w, r, false) }

// ship delivers a session's committed work the way its project is set up
// (core.Project.Delivery): onto the default branch, or as a pull request.
// needTitle is the /pr route's old contract; on /ship the projects service
// asks for a title only where a pull request needs one.
func (s *Server) ship(w http.ResponseWriter, r *http.Request, needTitle bool) {
	var in struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if (needTitle || s.deps.Deliver == nil) && strings.TrimSpace(in.Title) == "" {
		httpError(w, http.StatusBadRequest, "title is required")
		return
	}
	sess, err := s.deps.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	// Projects knows a working tree by the session that created it, which
	// after a handoff is not this one. It announces the result on the bus
	// itself.
	var res shipResult
	switch {
	case s.deps.Deliver != nil:
		res.Delivery, err = s.deps.Deliver(r.Context(), sess.ProjectID, sess.Checkout(), sess.ID, in.Title, in.Body)
	default:
		// Without the adapter there are only pull requests.
		var pr core.PullRequest
		if s.deps.OpenPR != nil {
			pr, err = s.deps.OpenPR(r.Context(), sess.ProjectID, sess.Checkout(), sess.ID, in.Title, in.Body)
		} else {
			pr, err = s.deps.Projects.OpenPR(r.Context(), sess.ProjectID, sess.Checkout(), in.Title, in.Body)
		}
		res.Delivery = core.Delivery{Mode: core.DeliveryPullRequest, Branch: pr.Branch, PR: &pr, URL: pr.URL}
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if res.PR != nil {
		res.Number, res.Title = res.PR.Number, res.PR.Title
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request) {
	if s.deps.Deliveries == nil {
		missing(w, "the list of deliveries")
		return
	}
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	v, err := s.deps.Deliveries(r.Context(), r.URL.Query().Get("project"), limit)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	writeJSON(w, http.StatusOK, keep(v, func(d core.Delivered) bool { return sees(d.ProjectID) }))
}

func (s *Server) sessionJobs(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Nodes.Jobs(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

// checkoutCall runs one of the working-tree adapters of Deps for a session.
func (s *Server) checkoutCall(w http.ResponseWriter, r *http.Request, what string, fn func(ctx context.Context, projectID, checkoutID string) (any, error)) {
	if fn == nil {
		missing(w, what)
		return
	}
	sess, err := s.deps.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	v, err := fn(r.Context(), sess.ProjectID, sess.Checkout())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeAny(w, v)
}

func (s *Server) sessionCheckout(w http.ResponseWriter, r *http.Request) {
	s.checkoutCall(w, r, "the working tree status", s.deps.CheckoutStatus)
}

func (s *Server) syncSession(w http.ResponseWriter, r *http.Request) {
	s.checkoutCall(w, r, "synchronising the working tree", s.deps.SyncCheckout)
}

func (s *Server) sessionArtifacts(w http.ResponseWriter, r *http.Request) {
	if s.deps.Artifacts == nil {
		missing(w, "the artifact list")
		return
	}
	v, err := s.deps.Artifacts(r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if v == nil {
		v = []struct{}{}
	}
	writeAny(w, v)
}

// downloadArtifact sends a file an agent built. Whatever it contains, the
// browser must store it and never interpret it on our origin: it is always
// an attachment of an opaque type, with sniffing off and, should a browser
// display it regardless, a policy that runs nothing.
func (s *Server) downloadArtifact(w http.ResponseWriter, r *http.Request) {
	if s.deps.OpenArtifact == nil {
		missing(w, "downloading artifacts")
		return
	}
	name := r.PathValue("name")
	if !validFileName(name) {
		httpError(w, http.StatusBadRequest, "invalid artifact name")
		return
	}
	f, err := s.deps.OpenArtifact(r.PathValue("id"), name)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "attachment"
	}
	h.Set("Content-Disposition", disposition)
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	// Artifacts can be large; the per-write deadline replaces a total one.
	http.ServeContent(w, r, "", time.Time{}, f)
}

// -------------------------------------------------------------------- inbox

// listQuestions lists the open ones, or all a session asked, answered ones too.
func (s *Server) listQuestions(w http.ResponseWriter, r *http.Request) {
	list := func() ([]core.Question, error) { return s.deps.Inbox.Open(r.Context(), r.URL.Query().Get("project")) }
	if id := r.URL.Query().Get("session"); id != "" {
		list = func() ([]core.Question, error) {
			sess, err := s.deps.Sessions.Get(r.Context(), id)
			if err != nil {
				return nil, err
			}
			all, err := s.deps.Inbox.Asked(r.Context(), sess.ProjectID)
			return keep(all, func(q core.Question) bool { return q.SessionID == id }), err
		}
	}
	v, err := list()
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	writeJSON(w, http.StatusOK, keep(v, func(q core.Question) bool { return sees(q.ProjectID) }))
}

func (s *Server) answerQuestion(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Answer string `json:"answer"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Answer) == "" {
		httpError(w, http.StatusBadRequest, "answer is required")
		return
	}
	q, err := s.deps.Inbox.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := s.access.AdoptSession(r.Context(), q.SessionID, currentUser(r).ID); err != nil {
		s.writeErr(w, r, err)
		return
	}
	// The options an agent offered are its own words.
	if !slices.Contains(q.Options, in.Answer) {
		if err := s.screen(core.WithThen(r.Context(), core.GuardThen{Question: q.ID}), core.GuardQuestion, q.ProjectID, q.SessionID, in.Answer); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	if err := s.deps.Inbox.Answer(r.Context(), r.PathValue("id"), in.Answer); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func truthy(v string) bool { return v == "1" || v == "true" }

func (s *Server) listIdeas(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v, err := s.deps.Inbox.Ideas(r.Context(), q.Get("project"), truthy(q.Get("unassigned")))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	writeJSON(w, http.StatusOK, keep(v, func(i core.Idea) bool { return sees(i.ProjectID) }))
}

func (s *Server) addIdea(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProjectID string   `json:"project_id"`
		Text      string   `json:"text"`
		Files     []string `json:"files"`
		After     []string `json:"after"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, "text is required")
		return
	}
	// An idea without a project is in the administrators' unsorted pile.
	if !s.allow(w, r, access.Project, in.ProjectID, access.Use) {
		return
	}
	files, ok := s.takeFiles(w, r, in.Files)
	if !ok {
		return
	}
	if err := s.screenFiles(r.Context(), in.ProjectID, files); err != nil {
		s.writeErr(w, r, err)
		return
	}
	idea := core.Idea{ID: cmp.Or(core.RequestID(r.Context(), "idea"), core.NewID()),
		ProjectID: in.ProjectID, Text: in.Text, Source: "web", UserID: currentUser(r).ID, After: in.After}
	var err error
	if there, err := s.deps.Inbox.GetIdea(r.Context(), idea.ID); err == nil {
		writeJSON(w, http.StatusOK, there) // sent again
		return
	}
	if len(files) > 0 {
		// Before the idea is there: it may be started the moment it is.
		if idea.Files, err = s.deps.Attachments.KeepForIdea(idea.ID, files); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	kept := ""
	if len(idea.Files) > 0 {
		kept = idea.ID
	}
	// Agents of the project see its ideas before one is started. When it
	// cannot be checked now, that happens when it goes to a session. One that
	// waits for the owner of the project keeps its files.
	if err := s.screen(core.WithThen(r.Context(), core.GuardThen{Idea: &idea}), core.GuardIdea, in.ProjectID, "", in.Text); errors.Is(err, core.ErrRefused) {
		if kept != "" && !errors.Is(err, core.ErrHeld) {
			_ = s.deps.Attachments.DropIdea(kept)
		}
		s.writeErr(w, r, err)
		return
	}
	idea, err = s.deps.Inbox.AddIdea(r.Context(), idea)
	if err != nil {
		if kept != "" {
			_ = s.deps.Attachments.DropIdea(kept)
		}
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, idea)
}

func (s *Server) startIdea(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProjectID string `json:"project_id"`
		// The optional choices of core.StartSession.
		Agent     core.AgentKind `json:"agent"`
		AccountID string         `json:"account_id"`
		Model     string         `json:"model"`
		Effort    string         `json:"effort"`
		Title     string         `json:"title"`
		// What the session is told instead of the idea as it was written
		// down; absent means the idea's own text and files.
		Prompt *string   `json:"prompt"`
		Files  *[]string `json:"files"`
		// Early starts it although ideas it waits for are not done.
		Early bool `json:"early"`
	}
	if !readJSON(w, r, &in, true) {
		return
	}
	if in.Agent != "" && !knownAgent(in.Agent) {
		httpError(w, http.StatusBadRequest, "unknown agent "+strconv.Quote(string(in.Agent)))
		return
	}
	if !validOption(in.Model) || !validOption(in.Effort) {
		httpError(w, http.StatusBadRequest, "model and effort must be short single-line texts")
		return
	}
	idea, err := s.deps.Inbox.GetIdea(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	projectID := in.ProjectID
	if projectID == "" {
		projectID = idea.ProjectID
	}
	if projectID == "" {
		httpError(w, http.StatusBadRequest, "project_id is required: the idea is not sorted into a project")
		return
	}
	if !s.allow(w, r, access.Project, projectID, access.Use) {
		return
	}
	if in.AccountID != "" && !s.allow(w, r, access.Account, in.AccountID, access.Use) {
		return
	}
	if err := s.sandboxed(currentUser(r)); err != nil {
		s.writeErr(w, r, err)
		return
	}
	var given []core.InFile
	if in.Files != nil {
		var ok bool
		if given, ok = s.takeFiles(w, r, *in.Files); !ok {
			return
		}
	}
	if q, ok := s.deps.Sessions.(requestedSession); ok {
		if sess, ok := q.Requested(r.Context()); ok && s.allow(w, r, access.Project, sess.ProjectID, access.Use) {
			if idea.SessionID == "" {
				_ = s.deps.Inbox.AssignIdea(r.Context(), idea.ID, sess.ID)
			}
			writeJSON(w, http.StatusOK, sess)
			return
		}
	}
	// From here on nobody else starts it: not a second click, not Discord,
	// not the automatic start.
	idea, release, err := s.deps.Inbox.ClaimIdea(r.Context(), idea.ID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	defer release()
	if o, ok := s.deps.Inbox.(ideaOrderer); ok && !in.Early && idea.SessionID == "" && len(idea.After) > 0 {
		ahead, err := o.Ahead(r.Context())
		if err == nil && len(ahead[idea.ID]) > 0 {
			err = fmt.Errorf("%w: %s", core.ErrConflict, core.AheadReason(idea.ProjectID, ahead[idea.ID]))
		}
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	prompt := idea.Text
	if in.Prompt != nil && strings.TrimSpace(*in.Prompt) != "" {
		prompt = *in.Prompt
	}
	ctx := r.Context()
	if strings.TrimSpace(prompt) == strings.TrimSpace(idea.Text) {
		// Whoever wrote it answers for it, not who starts it.
		ctx = core.WithAuthor(ctx, idea.UserID)
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = titleFrom(prompt)
	}
	if in.Files == nil && len(idea.Files) > 0 && s.deps.Attachments != nil {
		var gone []string
		given, gone = s.deps.Attachments.ForIdea(idea)
		prompt = attach.Mention(prompt, nil, gone)
	}
	own := core.OwnWork("")
	if idea.Own() && in.Files == nil && strings.TrimSpace(prompt) == strings.TrimSpace(idea.Text) {
		own = core.OwnIdea // nobody is judged by what Galactus wrote
	}
	sess, err := s.deps.Sessions.Start(ctx, core.StartSession{
		Own:       own,
		ProjectID: projectID,
		Agent:     in.Agent,
		AccountID: in.AccountID,
		Title:     title,
		Prompt:    prompt,
		Model:     in.Model,
		Effort:    in.Effort,
		Files:     given,
		IdeaID:    idea.ID,
	})
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.bind(r, sess.ID)
	if err := s.deps.Inbox.AssignIdea(r.Context(), idea.ID, sess.ID); err != nil {
		// The session runs. Failing the request would invite a retry and a
		// second session for the same idea, so the session is returned and
		// the idea stays listed as unassigned.
		s.log.Error("api: session started but idea could not be assigned", "idea", idea.ID, "session", sess.ID, "err", err)
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) prioritizeIdea(w http.ResponseWriter, r *http.Request) {
	p, ok := readPriority(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Inbox.PrioritizeIdea(r.Context(), id, p); err != nil {
		s.writeErr(w, r, err)
		return
	}
	idea, err := s.deps.Inbox.GetIdea(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, idea)
}

func (s *Server) moveIdea(w http.ResponseWriter, r *http.Request) {
	var in struct {
		// Empty moves the idea back to "unsorted".
		ProjectID *string `json:"project_id"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.ProjectID == nil {
		httpError(w, http.StatusBadRequest, "project_id is required (empty for unsorted)")
		return
	}
	if !s.allow(w, r, access.Project, *in.ProjectID, access.Use) {
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Inbox.MoveIdea(r.Context(), id, *in.ProjectID); err != nil {
		s.writeErr(w, r, err)
		return
	}
	idea, err := s.deps.Inbox.GetIdea(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, idea)
}

// titleFrom makes a session title from the first line of a text.
func titleFrom(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return truncate(strings.TrimSpace(line), 80)
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

// ----------------------------------------------------------------- accounts

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Accounts.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	uses := s.uses(r, access.Account)
	writeJSON(w, http.StatusOK, keep(v, func(a core.Account) bool { return uses(a.ID) }))
}

func (s *Server) addAccount(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider core.AgentKind `json:"provider"`
		Label    string         `json:"label"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if !knownAgent(in.Provider) {
		httpError(w, http.StatusBadRequest, "provider must be claude, codex or antigravity")
		return
	}
	a, err := s.deps.Accounts.Add(r.Context(), in.Provider, strings.TrimSpace(in.Label))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.own(r, access.Account, a.ID)
	writeJSON(w, http.StatusOK, a)
}

// accountChecker is the part of the session manager that asks an account's
// CLI for its plan, models and usage. It is optional like the manager's
// other extras: without it the route answers 501.
type accountChecker interface {
	CheckAccount(ctx context.Context, accountID string) (core.Account, error)
}

// checkAccount asks the account's CLI now and answers with the account as it
// stands afterwards. That the CLI is signed out or told nothing is in the
// account (info.error), not an error of this request: the check itself ran.
func (s *Server) checkAccount(w http.ResponseWriter, r *http.Request) {
	c, ok := s.deps.Sessions.(accountChecker)
	if !ok {
		httpError(w, http.StatusNotImplemented, "this server cannot check accounts")
		return
	}
	a, err := c.CheckAccount(r.Context(), r.PathValue("id"))
	if err != nil && a.ID == "" {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// listAgents answers with what each provider offers across the accounts in
// the pool: the models their CLIs listed, with the efforts each takes.
// Providers no account has reported for are listed without models.
func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.deps.Accounts.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	uses := s.uses(r, access.Account)
	accounts = keep(accounts, func(a core.Account) bool { return uses(a.ID) })
	catalog := core.Catalog(accounts)
	out := []core.AgentCatalog{}
	seen := map[core.AgentKind]bool{}
	add := func(k core.AgentKind) {
		if seen[k] {
			return
		}
		seen[k] = true
		c, ok := catalog[k]
		if !ok {
			c = core.AgentCatalog{Agent: k}
		}
		if c.Models == nil {
			c.Models = []core.Model{}
		}
		out = append(out, c)
	}
	for _, k := range offeredProviders {
		add(k)
	}
	for _, a := range accounts {
		add(a.Provider)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) removeAccount(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Accounts.Remove(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := s.access.Forget(r.Context(), access.Account, r.PathValue("id")); err != nil {
		s.log.Warn("api: sharing of a removed account not dropped", "err", err)
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) setAccountDisabled(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Disabled *bool `json:"disabled"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Disabled == nil {
		httpError(w, http.StatusBadRequest, "disabled is required")
		return
	}
	if err := s.deps.Accounts.SetDisabled(r.Context(), r.PathValue("id"), *in.Disabled); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) setHeadroom(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Percent *int `json:"percent"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Percent == nil {
		httpError(w, http.StatusBadRequest, "percent is required")
		return
	}
	if err := s.deps.Accounts.SetHeadroom(r.Context(), r.PathValue("id"), *in.Percent); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) setAccountSize(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Size *float64 `json:"size"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Size == nil {
		httpError(w, http.StatusBadRequest, "size is required")
		return
	}
	if err := s.deps.Accounts.SetSize(r.Context(), r.PathValue("id"), *in.Size); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) setKeepWindow(w http.ResponseWriter, r *http.Request) {
	k, ok := s.deps.Sessions.(windowKeeper)
	if !ok {
		missing(w, "keeping usage windows running")
		return
	}
	on, ok := readOnOff(w, r)
	if !ok {
		return
	}
	if err := k.SetKeepWindow(r.Context(), r.PathValue("id"), on); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// -------------------------------------------------------------------- nodes

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Nodes.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	uses := s.uses(r, access.Node)
	writeJSON(w, http.StatusOK, keep(v, func(n core.Node) bool { return uses(n.ID) }))
}

func (s *Server) getNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.deps.Nodes.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) removeNode(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Nodes.Remove(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := s.access.Forget(r.Context(), access.Node, r.PathValue("id")); err != nil {
		s.log.Warn("api: sharing of a removed node not dropped", "err", err)
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) renameNode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if err := s.deps.Nodes.Rename(r.Context(), r.PathValue("id"), in.Name); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) setNodeLimits(w http.ResponseWriter, r *http.Request) {
	var in struct {
		proto.Limits
		Isolation *proto.Isolation `json:"isolation"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Cores < 0 {
		httpError(w, http.StatusBadRequest, "cores must not be negative")
		return
	}
	if in.Isolation != nil {
		in.Limits.Isolation = *in.Isolation
	} else {
		// A client that does not know the level must not lower it.
		n, err := s.deps.Nodes.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		in.Limits.Isolation = n.Limits.Isolation
	}
	if err := s.deps.Nodes.SetLimits(r.Context(), r.PathValue("id"), in.Limits); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) enrolToken(w http.ResponseWriter, r *http.Request) {
	in := struct {
		TTLMinutes int `json:"ttl_minutes"`
	}{TTLMinutes: 30}
	if !readJSON(w, r, &in, true) {
		return
	}
	// A token lets a machine join and receive the user's code; a day is the
	// longest it may stay valid unused.
	if in.TTLMinutes < 1 || in.TTLMinutes > 24*60 {
		httpError(w, http.StatusBadRequest, "ttl_minutes must be between 1 and 1440")
		return
	}
	token, err := s.deps.Nodes.NewEnrolToken(r.Context(), time.Duration(in.TTLMinutes)*time.Minute)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	// The command in one piece (enrol, then run in the foreground) and its
	// parts, from which the dialog offers "run until I close the terminal"
	// and "install as a background service".
	cmd := core.NewEnrolCommand(s.cfg.NodeHelperFlake, s.cfg.NodeURL, token)
	if !s.msi.published(r.Context()) {
		cmd.MSI = ""
	}
	writeJSON(w, http.StatusOK, cmd)
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// nodeScreenshot passes on an image made by a node. The node is not trusted
// with what the browser makes of it: the type is fixed, and bytes that are
// not a PNG are not sent at all. That the UI must fetch() it (an <img> is
// refused by checkAPIRequest) keeps other pages from embedding the screen.
func (s *Server) nodeScreenshot(w http.ResponseWriter, r *http.Request) {
	png, err := s.deps.Nodes.Screenshot(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if !bytes.HasPrefix(png, pngMagic) {
		httpError(w, http.StatusBadGateway, "the node did not return a PNG image")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(png)))
	_, _ = w.Write(png)
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	j, err := s.deps.Nodes.GetJob(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Nodes.CancelJob(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}
