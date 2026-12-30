package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/im-pingo/liveforge/config"
	configruntime "github.com/im-pingo/liveforge/config/runtime"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/cli"
	aigcmod "github.com/im-pingo/liveforge/module/aigc"
	alarmenrichmod "github.com/im-pingo/liveforge/module/alarmenrich"
	analyzemod "github.com/im-pingo/liveforge/module/analyze"
	"github.com/im-pingo/liveforge/module/api"
	"github.com/im-pingo/liveforge/module/auth"
	billingmod "github.com/im-pingo/liveforge/module/billing"
	capturemod "github.com/im-pingo/liveforge/module/capture"
	chatmod "github.com/im-pingo/liveforge/module/chat"
	"github.com/im-pingo/liveforge/module/cluster"
	dvrmod "github.com/im-pingo/liveforge/module/dvr"
	gb28181mod "github.com/im-pingo/liveforge/module/gb28181"
	highlightmod "github.com/im-pingo/liveforge/module/highlight"
	"github.com/im-pingo/liveforge/module/httpstream"
	metricsmod "github.com/im-pingo/liveforge/module/metrics"
	moderationmod "github.com/im-pingo/liveforge/module/moderation"
	"github.com/im-pingo/liveforge/module/notify"
	playoutmod "github.com/im-pingo/liveforge/module/playout"
	privacymod "github.com/im-pingo/liveforge/module/privacy"
	"github.com/im-pingo/liveforge/module/quota"
	"github.com/im-pingo/liveforge/module/record"
	restreammod "github.com/im-pingo/liveforge/module/restream"
	"github.com/im-pingo/liveforge/module/rtmp"
	"github.com/im-pingo/liveforge/module/rtsp"
	sipmod "github.com/im-pingo/liveforge/module/sip"
	sipgwmod "github.com/im-pingo/liveforge/module/sipgateway"
	srtmod "github.com/im-pingo/liveforge/module/srt"
	transcriptmod "github.com/im-pingo/liveforge/module/transcript"
	voiceaimod "github.com/im-pingo/liveforge/module/voiceai"
	webrtcmod "github.com/im-pingo/liveforge/module/webrtc"
	"github.com/im-pingo/liveforge/pkg/logger"
	"github.com/im-pingo/liveforge/pkg/tracing"
)

// version is injected at link time with -X main.version=<value>.
var version = "dev"

// publishVersion exposes the link-time version to modules that report it,
// such as GET /api/v1/server/info, which read core.Version.
func publishVersion() {
	core.Version = version
}

func newRuntimeManager(cfg *config.Config, configPath string, server *core.Server) (*configruntime.Manager, error) {
	source, err := configruntime.BuildSource(cfg.Runtime, configPath)
	if err != nil {
		return nil, err
	}
	manager, err := configruntime.NewManager(configruntime.Options{
		Source:       source,
		PollInterval: cfg.Runtime.PollInterval,
		LoadTimeout:  cfg.Runtime.LoadTimeout,
		Initial:      cfg,
		Apply: func(snapshot *configruntime.ConfigSnapshot, changeSet configruntime.ChangeSet) error {
			if err := server.UpdateConfigSnapshot(snapshot); err != nil {
				return fmt.Errorf("apply runtime config: %w", err)
			}
			logger.InitWithFormat(server.Config().Server.LogLevel, server.Config().Server.LogFormat)
			slog.Info("config snapshot published", "version", snapshot.Version.Value, "changes", len(changeSet.Changes), "restart_required", len(changeSet.Restart))
			return nil
		},
	})
	if err != nil {
		_ = source.Close()
		return nil, err
	}
	server.SetConfigManager(manager)
	return manager, nil
}

func initializeServerAndRuntime(ctx context.Context, server *core.Server, manager *configruntime.Manager) error {
	if err := server.Init(); err != nil {
		return fmt.Errorf("server init: %w", err)
	}
	if err := manager.Start(ctx); err != nil {
		return fmt.Errorf("start runtime config manager: %w", err)
	}
	return nil
}

func main() {
	if code, handled := cli.Main(os.Args[1:], version, os.Stdout, os.Stderr); handled {
		os.Exit(code)
	}

	configPath := flag.String("c", "configs/liveforge.yaml", "config file path")
	showVersion := flag.Bool("v", false, "show version")
	flag.Parse()

	if *showVersion {
		fmt.Printf("liveforge %s\n", version)
		os.Exit(0)
	}
	publishVersion()

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}

	logger.InitWithFormat(cfg.Server.LogLevel, cfg.Server.LogFormat)
	if err := tracing.Configure(tracing.Config{
		Enabled:     cfg.Tracing.Enabled,
		Endpoint:    cfg.Tracing.Endpoint,
		ServiceName: cfg.Tracing.ServiceName,
		SampleRatio: cfg.Tracing.SampleRatio,
	}); err != nil {
		log.Fatalf("failed to configure tracing: %v", err)
	}

	s := core.NewServer(cfg)
	manager, err := newRuntimeManager(cfg, *configPath, s)
	if err != nil {
		log.Fatalf("failed to configure runtime config manager: %v", err)
	}
	if cfg.AudioCodec.Enabled {
		s.StreamHub().SetAudioCodecEnabled(true)
	}

	// Auth module must be registered before protocol modules
	// so its hooks are in place when connections arrive.
	if cfg.Auth.Enabled {
		s.RegisterModule(auth.NewModule())
	}

	if cfg.RTMP.Enabled {
		s.RegisterModule(rtmp.NewModule())
	}

	if cfg.RTSP.Enabled {
		s.RegisterModule(rtsp.NewModule())
	}

	if cfg.HTTP.Enabled {
		s.RegisterModule(httpstream.NewModule())
	}

	if cfg.SRT.Enabled {
		s.RegisterModule(srtmod.NewModule())
	}

	if cfg.WebRTC.Enabled {
		s.RegisterModule(webrtcmod.NewModule())
	}

	// SIP must be registered before GB28181 so its service is available.
	var sipModule *sipmod.Module
	if cfg.SIP.Enabled {
		sipModule = sipmod.NewModule()
		s.RegisterModule(sipModule)
	}

	if cfg.GB28181.Enabled {
		if sipModule == nil {
			log.Fatal("gb28181 requires sip to be enabled")
		}
		s.RegisterModule(gb28181mod.NewModule(sipModule.Service()))
	}

	var sipgwModule *sipgwmod.Module
	if cfg.SIP.Gateway.Enabled {
		if sipModule == nil {
			log.Fatal("sip gateway requires sip to be enabled")
		}
		sipgwModule = sipgwmod.NewModule(sipModule.Service())
		s.RegisterModule(sipgwModule)
	}

	// Notify must be registered before API so its WebSocket handler
	// is available when the API module registers routes.
	if cfg.Notify.HTTP.Enabled || cfg.Notify.WebSocket.Enabled {
		s.RegisterModule(notify.NewModule())
	}

	// Cluster must be registered before API so its signaling handlers
	// are available when the API module snapshots routes.
	if cfg.Cluster.Forward.Enabled || cfg.Cluster.Origin.Enabled {
		s.RegisterModule(cluster.NewModule())
	}

	// Analyze, moderation, and cluster must be registered before API so their
	// HTTP handlers are available when the API module snapshots routes.
	if cfg.Quota.Enabled {
		s.RegisterModule(quota.NewModule())
	}

	// Billing must be registered after quota so quota's tenant table is
	// reloaded before billing reconciles live usage against it.
	if cfg.Billing.Enabled {
		s.RegisterModule(billingmod.NewModule())
	}

	if cfg.Privacy.Enabled {
		s.RegisterModule(privacymod.NewModule())
	}

	if cfg.AIGC.Enabled {
		s.RegisterModule(aigcmod.NewModule())
	}

	if cfg.Analyze.Enabled {
		s.RegisterModule(analyzemod.NewModule())
	}

	if cfg.Moderation.Enabled {
		s.RegisterModule(moderationmod.NewModule())
	}

	if cfg.Transcript.Enabled {
		s.RegisterModule(transcriptmod.NewModule())
	}

	// Voice AI bridges inbound SIP calls, so it requires the gateway module
	// and must register before API snapshots routes.
	if cfg.VoiceAI.Enabled {
		if sipgwModule == nil {
			log.Fatal("voiceai requires the sip gateway to be enabled")
		}
		s.RegisterModule(voiceaimod.NewModule(sipgwModule))
	}

	if cfg.Capture.Enabled {
		s.RegisterModule(capturemod.NewModule())
	}

	if cfg.Highlight.Enabled {
		if !cfg.Capture.Enabled {
			log.Fatal("highlight requires capture to be enabled")
		}
		s.RegisterModule(highlightmod.NewModule())
	}

	// Chat registers its viewer WebSocket and management routes on the API
	// server, so it must be registered before the API module.
	if cfg.Chat.Enabled {
		s.RegisterModule(chatmod.NewModule())
	}

	// Restream must be registered before API so its status handler is
	// available when the API module snapshots routes.
	if cfg.Restream.Enabled {
		s.RegisterModule(restreammod.NewModule())
	}

	// Playout must be registered before API so its EPG and control handlers
	// are available when the API module snapshots routes.
	if cfg.Playout.Enabled {
		s.RegisterModule(playoutmod.NewModule())
	}

	if cfg.AlarmEnrich.Enabled {
		if !cfg.GB28181.Enabled || !cfg.Capture.Enabled {
			log.Fatal("alarm_enrich requires gb28181 and capture to be enabled")
		}
		s.RegisterModule(alarmenrichmod.NewModule())
	}

	if cfg.API.Enabled {
		s.RegisterModule(api.NewModule())
	}

	if cfg.Record.Enabled {
		s.RegisterModule(record.NewModule())
	}

	if cfg.DVR.Enabled {
		s.RegisterModule(dvrmod.NewModule())
	}

	if cfg.Metrics.Enabled {
		s.RegisterModule(metricsmod.NewModule())
	}

	if err := initializeServerAndRuntime(context.Background(), s, manager); err != nil {
		s.Shutdown()
		_ = manager.Close()
		log.Fatalf("server startup failed: %v", err)
	}

	slog.Info("server started", "version", version, "name", cfg.Server.Name)

	// Block until signal
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	for {
		sig := <-sigCh
		if sig == syscall.SIGHUP {
			slog.Info("received SIGHUP, scheduling config refresh", "source", manager.Status().Source)
			if err := manager.Refresh(context.Background()); err != nil {
				slog.Error("config refresh scheduling failed", "error", err)
			}
			continue
		}
		slog.Info("shutting down", "signal", sig.String())
		break
	}

	s.Shutdown()
	_ = manager.Close()
	shutdownTracing, cancelShutdownTracing := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdownTracing()
	if err := tracing.Shutdown(shutdownTracing); err != nil {
		slog.Warn("tracing shutdown incomplete", "error", err)
	}
	slog.Info("server stopped")
}
