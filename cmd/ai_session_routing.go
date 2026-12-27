package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/providers/transport"
)

func routedSessionBackend(cmd *cobra.Command, cfg *config.Config, database *db.DB, dbPath string, conv *db.ChatConversation, turnFile string, project *db.ChatProjectContext, projectID int64, mcpArgs []string, cancel context.CancelFunc) (chat.Backend, error) {
	noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly) // a file cut later must not read as the switch off
	configuredPreferred := cfg.AI.ConfiguredProviderID()
	mode := conv.RoutingMode
	if mode == "" {
		mode = "pinned"
	}
	pinProvider, pinModel := conv.Provider, conv.Model
	// An unwired provider is refused before any pin or actual is written
	// (the conversation keeps its routing); the one judged is the provider
	// this conversation uses: a CLI override, else its pin, else the setting.
	flagPinned := flagProvider != "" || cmd.Flags().Changed("model") || cmd.Flags().Changed("provider")
	uses := cfg.AI.Provider
	if !flagPinned && mode == "pinned" && pinProvider != "" {
		uses = pinProvider
	}
	if transport.Unwired(uses) {
		return nil, transport.UnwiredError(uses)
	}
	if flagPinned {
		mode = "pinned"
		pinProvider, pinModel = cfg.AI.Provider, aiSessionFlagModel
		if err := providers.Allowed(pinProvider); err != nil {
			return nil, err
		}
		if err := database.SetChatRouting(conv.ID, mode, pinProvider, pinModel); err != nil {
			return nil, err
		}
	}
	if pinProvider == "" {
		pinProvider = cfg.AI.Provider
	}
	// A pair a custom ai.fallback.peers list breaks is fallback off.
	if mode == "pinned" || !cfg.AI.FallbackOn() {
		provider := cfg.AI.Provider
		model := ""
		reason := "fallback_disabled"
		if mode == "pinned" {
			provider = pinProvider
			model = pinModel
			reason = "explicit_pin"
		}
		if err := providers.Allowed(provider); err != nil {
			return nil, err
		}
		if model == "" {
			_, model = providers.ResolveModelsFor(cfg, provider)
		}
		backend, err := buildSessionActual(cmd.Context(), cmd, cfg, database, dbPath, conv, turnFile, project, projectID, mcpArgs, cancel, provider, model)
		if err != nil {
			return nil, err
		}
		if err := database.SetChatActual(conv.ID, provider, model, reason); err != nil {
			_ = backend.Close()
			return nil, err
		}
		return &sessionMetadataBackend{Backend: backend, ready: chat.Event{Type: chat.EventSessionReady, Provider: provider, Model: model, PreferredProvider: configuredPreferred, RoutingMode: mode, Reason: reason}}, nil
	}
	if err := cfg.AI.Validate(); err != nil {
		return nil, err
	}
	health, healthErr := providerhealth.Installation()
	if healthErr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "AI chat routing: %v\n", healthErr)
	}
	router := &providerrouting.Router{Health: health, Diagnostic: func(err error) { fmt.Fprintf(cmd.ErrOrStderr(), "AI chat routing: %v\n", err) }}
	// Automatically offered native tools are optional on quota preflight
	// (owner ask971). The selected transport builds its own tools; required
	// attachments, connections and policy remain independent gates below.
	sticky, stickyReason := conv.ActualProvider, conv.RoutingReason
	return chat.NewRoutingBackend(chat.RoutingOptions{
		Router: router, Mode: mode, Preferred: configuredPreferred,
		Select: func(ctx context.Context, c chat.Command) (providerrouting.Request, string, error) {
			if mode != "pinned" {
				if err := providers.Allowed(cfg.AI.Provider); err != nil {
					return providerrouting.Request{}, "policy_denied", err
				}
			}
			req := providerrouting.Request{Preferred: cfg.AI.Provider, Reserve: cfg.AI.Fallback.Provider, Peers: cfg.AI.Fallback.PeerList(), Mode: providerrouting.Pinned, Tier: digest.TierStrong, Profile: providers.ToolPreflight, Retry: providerrouting.BeforeChild, Revision: providers.RoutingRevision(cfg)}
			reason := "fallback_disabled"
			if mode == "pinned" {
				req.Preferred = pinProvider
				reason = "explicit_pin"
			} else if cfg.AI.FallbackOn() {
				req.Mode = providerrouting.PreferredReserve
				reason = ""
				if sticky != "" && sticky == cfg.AI.Fallback.Provider {
					req.Preferred, req.Reserve = sticky, cfg.AI.Provider
					// A different historical actual may predate a preference change;
					// retaining it does not establish that quota caused the route.
					reason = stickyReason
				}
			}
			req.Model = func(p string, _ digest.Tier) string {
				if mode == "pinned" && pinModel != "" {
					return pinModel
				}
				_, m := providers.ResolveModelsFor(cfg, p)
				return m
			}
			req.CheckCapability = func(p string, _ providers.InvocationProfile) (bool, error) {
				caps, known := providers.CapsFor(p)
				switch {
				case !known:
					return false, fmt.Errorf("no capability row for provider %q", p)
				case !chat.AttachesProjectFiles(caps) && len(chat.ProjectAttachments(project, cmd.ErrOrStderr())) > 0:
					return false, nil
				}
				if supported, err := sessionAttachmentCapability(caps, c.Attachments); err != nil || !supported {
					return supported, err
				}
				if p != cfg.AI.Provider {
					return reserveConnectionsCapable(cfg, database, p)
				}
				return true, nil
			}

			return req, reason, nil
		},
		Selected: func(p, m, reason string) error {
			if transport.Unwired(p) {
				return transport.UnwiredError(p) // before the sticky actual is written
			}
			if err := database.SetChatActual(conv.ID, p, m, reason); err != nil {
				return err
			}
			if mode != "pinned" {
				sticky, stickyReason = p, reason
			}
			return nil
		},
		Build: func(ctx context.Context, p, m string) (chat.Backend, error) {
			return buildSessionActual(ctx, cmd, cfg, database, dbPath, conv, turnFile, project, projectID, mcpArgs, cancel, p, m)
		},
	}), nil
}

type sessionMetadataBackend struct {
	chat.Backend
	ready chat.Event
}

func (b *sessionMetadataBackend) Start(ctx context.Context) (string, error) {
	sid, err := b.Backend.Start(ctx)
	b.ready.SessionID = sid
	return sid, err
}
func (b *sessionMetadataBackend) RoutingEvent() chat.Event { return b.ready }

// buildSessionActual is the session's backend on provider p, built anew when
// the owner changes what stays on this Mac (localOnlyBackend).
func buildSessionActual(ctx context.Context, cmd *cobra.Command, cfg *config.Config, database *db.DB, dbPath string, conv *db.ChatConversation, turnFile string, project *db.ChatProjectContext, projectID int64, mcpArgs []string, cancel context.CancelFunc, p, m string) (chat.Backend, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	b, err := newLocalOnlyBackend(ctx, func(ctx context.Context, rule config.LocalOnlyConfig) (chat.Backend, error) {
		actual := *cfg
		actual.AI.Provider = p
		actual.AI.LocalOnly = rule
		return buildSessionFor(ctx, cmd, actual, database, dbPath, conv, turnFile, project, projectID, mcpArgs, cancel, m)
	})
	if err != nil {
		return nil, err
	}
	b.beforeTurn = func(ctx context.Context, rule config.LocalOnlyConfig, c chat.Command, emit func(chat.Event)) (context.Context, chat.Command) {
		decideLocalTurns(ctx, cfg, rule, conv.ID, p, m)
		if text := localTurnsNoticeText(database, conv.ID, c.TurnID); text != "" {
			emit(chat.Event{Type: chat.EventTextDelta, TurnID: c.TurnID, Text: text})
		}
		if chat.LeavesOutLocalTurns(conv.ID) {
			return ctx, c
		}
		if len(tickedSources(rule)) > 0 {
			ctx = keepOnThisMac(ctx) // the replay and the text hold what a cloud model may not get
		}
		return ctx, c.OnThisMac()
	}
	return b, nil
}

// buildSessionFor builds the prompt, the connectors and the transport of a
// session under actual, the config with the session's own provider.
func buildSessionFor(ctx context.Context, cmd *cobra.Command, actual config.Config, database *db.DB, dbPath string, conv *db.ChatConversation, turnFile string, project *db.ChatProjectContext, projectID int64, mcpArgs []string, cancel context.CancelFunc, m string) (chat.Backend, error) {
	p := actual.AI.Provider
	if transport.Unwired(p) {
		// Before the claude.ai resolution and its connector write, which
		// read such an id as Claude (providers.ByID).
		return nil, transport.UnwiredError(p)
	}
	claudeAI := resolveClaudeAI(&actual, aiSessionFlagSurface, conv.ID, os.Environ(), cmd.ErrOrStderr())
	writeUnavailableConnectors(dbPath, claudeAI, cmd.ErrOrStderr())
	opts := sessionPromptOptions(&actual, aiSessionFlagSurface, projectID, time.Now(), claudeAI.prompt, conv)
	var codexSlack []string
	if live, ok := slackLiveFor(p); ok && aiSessionFlagSurface == "main" {
		if slackRows, err := database.ListSlackLiveStatus(); err != nil {
			// Fail closed: no Live promise and no apps for either provider.
			fmt.Fprintf(cmd.ErrOrStderr(), "Live Slack is off: reading its status: %v\n", err)
		} else {
			got := live.chat(slackLiveChatInput{rows: slackRows, cfg: &actual, claudeAI: claudeAI, warn: cmd.ErrOrStderr()})
			opts.SlackLive, codexSlack = got.live, got.codexSlack
		}
	}
	prompt, err := chat.BuildSystemPrompt(ctx, database, &actual, opts)
	if err != nil {
		return nil, err
	}
	var mounted []ai.ExternalMCPServer
	backend, err := newSessionBackend(sessionWiring{cfg: &actual, database: database, dbPath: dbPath, conv: conv, model: m, prompt: prompt, mcpArgs: mcpArgs, turnFile: turnFile, project: project, chatProjectID: projectID, warn: cmd.ErrOrStderr(), claudeAI: claudeAI, codexSlack: codexSlack, onMounted: func(ext []ai.ExternalMCPServer) { mounted = ext }})
	if err != nil {
		return nil, err
	}
	return policyCheckedBackend{Backend: backend, provider: p, mounted: mounted, claudeAIOn: claudeAI.mode.On, end: cancel}, nil
}

// A connection the reserve's launch environment cannot carry
// (quickConnectionEnv, codexEnvSkips) cannot be silently dropped by a
// reserve selection. This performs no model/tool probe.
func reserveConnectionsCapable(cfg *config.Config, database *db.DB, provider string) (bool, error) {
	env := quickConnectionEnv(provider)
	if env == nil {
		return true, nil
	}
	conns, err := database.ListEnabledExternalConnections()
	if err != nil {
		return false, fmt.Errorf("listing reserve Quick Connections: %w", err)
	}
	return len(codexEnvSkips(cfg, dropUnmountable(database, conns), env)) == 0, nil
}

// sessionAttachmentCapability reports whether a transport with caps takes
// the turn's files: one that takes images and PDFs takes every kind (its
// own size checks run at the turn); a replay transport takes them as
// chat.TurnAttachments does (a PDF never).
func sessionAttachmentCapability(caps providers.Capabilities, attachments []chat.Attachment) (bool, error) {
	if chat.AttachesProjectFiles(caps) {
		return true, nil
	}
	_, _, err := chat.TurnAttachments("", attachments, chat.AttachmentCapsOf(caps))
	if err == nil {
		return true, nil
	}
	var rejection *chat.AttachmentError
	if errors.As(err, &rejection) && rejection.CapabilityMissing {
		return false, nil
	}
	return false, fmt.Errorf("checking turn attachments: %w", err)
}
