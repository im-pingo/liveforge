package config

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const aiExampleDir = "../examples/ai-backends"

func TestAIExampleConfigLoads(t *testing.T) {
	// The example YAML expands these placeholders; clear them so the test is
	// deterministic regardless of the developer's shell environment.
	t.Setenv("TWILIO_ACCOUNT_SID", "")
	t.Setenv("TWILIO_AUTH_TOKEN", "")
	t.Setenv("CHATBOT_WEBHOOK_SECRET", "")

	cfg, err := Load(filepath.Join(aiExampleDir, "liveforge.example.yaml"))
	if err != nil {
		t.Fatalf("Load example config: %v", err)
	}

	if cfg.Server.Name != "liveforge-ai-example" {
		t.Errorf("server.name = %q, want liveforge-ai-example", cfg.Server.Name)
	}
	if !cfg.API.Enabled || cfg.API.Listen != ":8090" {
		t.Errorf("api = %+v, want enabled on :8090", cfg.API)
	}
	if !cfg.Metrics.Enabled || cfg.Metrics.Listen != ":9090" || cfg.Metrics.Path != "/metrics" || !cfg.Metrics.OtelGenAI {
		t.Errorf("metrics = %+v, want enabled :9090 /metrics with otel_genai", cfg.Metrics)
	}

	if !cfg.Analyze.Enabled || cfg.Analyze.Mode != "jobs" {
		t.Fatalf("analyze = %+v, want enabled jobs mode", cfg.Analyze)
	}
	if got, want := cfg.Analyze.Endpoint, "http://analyze-backend:9000/analyze"; got != want {
		t.Errorf("analyze.endpoint = %q, want %q", got, want)
	}
	if cfg.Analyze.Format != AnalyzeFormatRaw || cfg.Analyze.Sampling != AnalyzeSamplingAll || !cfg.Analyze.Video || !cfg.Analyze.Audio {
		t.Errorf("analyze default policy = %+v, want raw/all video+audio", cfg.Analyze.Policy())
	}
	if len(cfg.Analyze.Backends) != 2 {
		t.Fatalf("analyze.backends len = %d, want 2", len(cfg.Analyze.Backends))
	}
	vlm := cfg.Analyze.Backends[0]
	if vlm.Name != "vlm" || vlm.Endpoint != "http://analyze-backend:9000/analyze" {
		t.Errorf("vlm backend = %+v", vlm)
	}
	if vlm.Sampling != "fps:1" || vlm.Format != AnalyzeFormatJPEG || vlm.Interval != 5*time.Second {
		t.Errorf("vlm backend sampling/format/interval = %q/%q/%s, want fps:1/jpeg/5s", vlm.Sampling, vlm.Format, vlm.Interval)
	}
	if vlm.Video == nil || !*vlm.Video {
		t.Errorf("vlm backend video override = %v, want true", vlm.Video)
	}
	if vlm.Audio == nil || *vlm.Audio {
		t.Errorf("vlm backend audio override = %v, want false", vlm.Audio)
	}
	asr := cfg.Analyze.Backends[1]
	if asr.Name != "asr" || asr.Endpoint != "http://asr-backend:9201/analyze" {
		t.Errorf("asr backend = %+v", asr)
	}
	if asr.Sampling != AnalyzeSamplingAll || asr.Format != AnalyzeFormatRaw || asr.AudioFormat != AnalyzeAudioFormatPCM16K {
		t.Errorf("asr backend sampling/format/audio_format = %q/%q/%q, want all/raw/pcm16k", asr.Sampling, asr.Format, asr.AudioFormat)
	}
	if asr.Video == nil || *asr.Video {
		t.Errorf("asr backend video override = %v, want false", asr.Video)
	}
	if asr.Audio == nil || !*asr.Audio {
		t.Errorf("asr backend audio override = %v, want true", asr.Audio)
	}
	if asr.VAD == nil || !*asr.VAD {
		t.Errorf("asr backend vad override = %v, want true", asr.VAD)
	}
	resolved, ok := ResolveAnalyzeBackend(cfg.Analyze, "asr")
	if !ok {
		t.Fatalf("ResolveAnalyzeBackend(asr) not found")
	}
	if resolved.Config.Interval != 2*time.Second || resolved.Config.Timeout != 10*time.Second || resolved.Config.Video || !resolved.Config.Audio || !resolved.Config.VAD {
		t.Errorf("resolved asr backend = %+v, want inherited interval 2s timeout 10s audio-only pcm16k VAD", resolved.Config)
	}
	if !cfg.Analyze.Triggers.Enabled || cfg.Analyze.Triggers.Backend != "vlm" {
		t.Errorf("analyze.triggers = %+v, want enabled with backend vlm", cfg.Analyze.Triggers)
	}
	if got, want := cfg.Analyze.Triggers.Events, []string{"alarm", "moderation"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("analyze.triggers.events = %v, want %v", got, want)
	}
	if cfg.Analyze.Triggers.Duration != 30*time.Second || cfg.Analyze.Triggers.Cooldown != 30*time.Second {
		t.Errorf("analyze.triggers duration/cooldown = %s/%s, want 30s/30s", cfg.Analyze.Triggers.Duration, cfg.Analyze.Triggers.Cooldown)
	}

	if !cfg.Moderation.Enabled || len(cfg.Moderation.Rules) != 1 {
		t.Fatalf("moderation = %+v, want enabled with one rule", cfg.Moderation)
	}
	rule := cfg.Moderation.Rules[0]
	if rule.Type != "moderation" || rule.Label != "nsfw" || rule.MinScore != 0.6 || rule.Action != "event" {
		t.Errorf("moderation rule = %+v", rule)
	}
	if !cfg.Transcript.Enabled || !cfg.Transcript.FromAnalysis {
		t.Errorf("transcript = %+v, want enabled from_analysis", cfg.Transcript)
	}
	if !cfg.Capture.Enabled || cfg.Capture.OutputDir != "/data/captures" || cfg.Capture.FFmpegPath != "ffmpeg" {
		t.Errorf("capture = %+v", cfg.Capture)
	}
	if !cfg.Highlight.Enabled || cfg.Highlight.StreamPattern != "*" || !cfg.Highlight.Rewind {
		t.Errorf("highlight = %+v, want enabled on * with rewind", cfg.Highlight)
	}
	if got, want := cfg.Highlight.Events, []string{"analysis", "moderation", "alarm"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("highlight.events = %v, want %v", got, want)
	}
	if cfg.Highlight.PreRoll != 5*time.Second || cfg.Highlight.PostRoll != 5*time.Second || cfg.Highlight.Duration != 10*time.Second ||
		cfg.Highlight.MaxClip != 60*time.Second || cfg.Highlight.Cooldown != 30*time.Second ||
		cfg.Highlight.MaxHighlights != 256 || cfg.Highlight.Retention != 24*time.Hour {
		t.Errorf("highlight timing/limits = %+v, want pre/post 5s duration 10s max_clip 60s cooldown 30s max 256 retention 24h", cfg.Highlight)
	}
	if !cfg.DVR.Enabled || cfg.DVR.Storage != "local" || cfg.DVR.Listen != ":8070" || cfg.DVR.StreamPattern != "live/*" || cfg.DVR.Path != "/data/dvr/{stream_key}" {
		t.Errorf("dvr = %+v, want enabled local on :8070 for live/*", cfg.DVR)
	}
	if cfg.DVR.Window != 10*time.Minute || cfg.DVR.SegmentDuration != 6*time.Second || cfg.DVR.CleanupInterval != 30*time.Second {
		t.Errorf("dvr window/segment/cleanup = %s/%s/%s, want 10m/6s/30s", cfg.DVR.Window, cfg.DVR.SegmentDuration, cfg.DVR.CleanupInterval)
	}
	if !cfg.HTTP.Subtitles.Enabled || !cfg.HTTP.Subtitles.Bridge.Enabled || cfg.HTTP.Subtitles.Bridge.StreamPattern != "*" {
		t.Errorf("http_stream.subtitles = %+v, want enabled with bridge on *", cfg.HTTP.Subtitles)
	}
	if !cfg.HTTP.Dubs.Enabled || cfg.HTTP.Dubs.Suffix != "@dub-" || cfg.HTTP.Dubs.MaxRenditions != 8 {
		t.Errorf("http_stream.dubs = %+v, want enabled with suffix @dub- and 8 renditions", cfg.HTTP.Dubs)
	}

	if !cfg.VoiceAI.Enabled || cfg.VoiceAI.Protocol != "twilio" || cfg.VoiceAI.SampleRate != 8000 {
		t.Errorf("voiceai = %+v, want enabled twilio at 8000 Hz", cfg.VoiceAI)
	}
	if got, want := cfg.VoiceAI.Endpoint, "ws://voice-backend:9100/voice"; got != want {
		t.Errorf("voiceai.endpoint = %q, want %q", got, want)
	}
	if !cfg.VoiceAI.VAD.Enabled || !cfg.VoiceAI.VAD.BargeIn {
		t.Errorf("voiceai.vad = %+v, want enabled with barge_in", cfg.VoiceAI.VAD)
	}
	if !cfg.VoiceAI.AIGCNotice.Enabled || cfg.VoiceAI.AIGCNotice.Text == "" {
		t.Errorf("voiceai.aigc_notice = %+v, want enabled with notice text", cfg.VoiceAI.AIGCNotice)
	}

	if !cfg.Quota.Enabled || cfg.Quota.Window != time.Hour || len(cfg.Quota.Tenants) != 1 {
		t.Fatalf("quota = %+v, want enabled with one tenant over 1h", cfg.Quota)
	}
	tenant := cfg.Quota.Tenants[0]
	if tenant.Name != "demo" || tenant.StreamPattern != "live/*" ||
		tenant.MaxPublishers != 10 || tenant.MaxSubscribers != 100 ||
		tenant.MaxAnalyzeSessions != 4 || tenant.MaxVoiceCalls != 4 ||
		tenant.MaxCaptureBytes != 1073741824 {
		t.Errorf("quota tenant = %+v", tenant)
	}

	if !cfg.Privacy.Enabled || !cfg.Privacy.Redaction.Enabled {
		t.Errorf("privacy = %+v, want enabled with redaction", cfg.Privacy)
	}
	if got, want := cfg.Privacy.Redaction.Patterns, []string{"email", "credit_card", "phone"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("privacy.redaction.patterns = %v, want %v", got, want)
	}
	if cfg.Privacy.Consent.Default != "allow" {
		t.Errorf("privacy.consent.default = %q, want allow", cfg.Privacy.Consent.Default)
	}

	if !cfg.AIGC.Enabled || !cfg.AIGC.ImplicitSEI || !cfg.AIGC.PublishParams || cfg.AIGC.SEIInterval != 2*time.Second {
		t.Errorf("aigc = %+v, want enabled implicit_sei publish_params 2s", cfg.AIGC)
	}

	if !cfg.Chat.Enabled || cfg.Chat.StreamPattern != "*" || cfg.Chat.Access != "open" || !cfg.Chat.AnnounceHighlights {
		t.Errorf("chat = %+v, want enabled open on * with highlight announcements", cfg.Chat)
	}
	if got, want := cfg.Chat.Moderation.Endpoint, "http://chat-bot:9400/moderate"; got != want {
		t.Errorf("chat.moderation.endpoint = %q, want %q", got, want)
	}
	if cfg.Chat.Moderation.Timeout != 2*time.Second || !cfg.Chat.Moderation.FailOpen {
		t.Errorf("chat.moderation = %+v, want timeout 2s fail_open", cfg.Chat.Moderation)
	}
	if !cfg.Notify.HTTP.Enabled || len(cfg.Notify.HTTP.Endpoints) != 1 {
		t.Fatalf("notify.http = %+v, want enabled with one endpoint", cfg.Notify.HTTP)
	}
	chatEndpoint := cfg.Notify.HTTP.Endpoints[0]
	if got, want := chatEndpoint.URL, "http://chat-bot:9400/webhook"; got != want {
		t.Errorf("notify endpoint url = %q, want %q", got, want)
	}
	if chatEndpoint.Format != "json" || chatEndpoint.Secret != "" || chatEndpoint.Retry != 1 || chatEndpoint.Timeout != 3*time.Second {
		t.Errorf("notify chat endpoint = %+v, want json unsigned retry 1 timeout 3s", chatEndpoint)
	}
	if got := chatEndpoint.Events; len(got) != 1 || got[0] != "on_chat_message" {
		t.Errorf("notify endpoint events = %v, want [on_chat_message]", got)
	}

	if !cfg.SIP.Enabled || !cfg.SIP.Gateway.Enabled || cfg.SIP.Gateway.StreamPrefix != "sip" || cfg.SIP.Gateway.MaxCalls != 16 {
		t.Errorf("sip = %+v, want enabled gateway with max_calls 16", cfg.SIP)
	}
	if !cfg.RTMP.Enabled || !cfg.RTSP.Enabled || !cfg.WebRTC.Enabled || !cfg.SRT.Enabled || !cfg.HTTP.Enabled {
		t.Errorf("media listeners must all be enabled in the example config")
	}
}

type composeFile struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
}

type composeBuild struct {
	Context    string            `yaml:"context"`
	Dockerfile string            `yaml:"dockerfile"`
	Args       map[string]string `yaml:"args"`
}

type composeService struct {
	Image       string            `yaml:"image"`
	Build       *composeBuild     `yaml:"build"`
	Ports       []string          `yaml:"ports"`
	Environment map[string]string `yaml:"environment"`
	Volumes     []string          `yaml:"volumes"`
	DependsOn   yaml.Node         `yaml:"depends_on"`
	Profiles    []string          `yaml:"profiles"`
	Restart     string            `yaml:"restart"`
	Entrypoint  []string          `yaml:"entrypoint"`
	Command     []string          `yaml:"command"`
}

func loadComposeFile(t *testing.T, path string) composeFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read compose file: %v", err)
	}
	var parsed composeFile
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("parse compose file: %v", err)
	}
	return parsed
}

func (s composeService) dependsOn(t *testing.T) map[string]string {
	t.Helper()
	result := map[string]string{}
	if s.DependsOn.Kind == 0 {
		return result
	}
	var longForm map[string]struct {
		Condition string `yaml:"condition"`
	}
	if err := s.DependsOn.Decode(&longForm); err == nil {
		for name, dep := range longForm {
			result[name] = dep.Condition
		}
		return result
	}
	var shortForm []string
	if err := s.DependsOn.Decode(&shortForm); err != nil {
		t.Fatalf("unsupported depends_on shape: %v", err)
	}
	for _, name := range shortForm {
		result[name] = ""
	}
	return result
}

func (s composeService) publishes(hostPort string) bool {
	for _, mapping := range s.Ports {
		if mapping == hostPort {
			return true
		}
	}
	return false
}

func composeHostPort(t *testing.T, rawURL, field string) (string, string) {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" || parsed.Port() == "" {
		t.Fatalf("%s: %q must be an absolute URL with host and port", field, rawURL)
	}
	return parsed.Hostname(), parsed.Port()
}

func TestAIExampleComposeStack(t *testing.T) {
	t.Setenv("TWILIO_ACCOUNT_SID", "")
	t.Setenv("TWILIO_AUTH_TOKEN", "")
	t.Setenv("CHATBOT_WEBHOOK_SECRET", "")

	compose := loadComposeFile(t, filepath.Join(aiExampleDir, "docker-compose.yaml"))
	if compose.Name != "liveforge-ai-backends" {
		t.Errorf("compose name = %q, want liveforge-ai-backends", compose.Name)
	}
	for _, name := range []string{"liveforge", "analyze-backend", "asr-backend", "voice-backend", "chat-bot", "dub-backend", "dub-publisher", "publisher", "pipecat-bot", "realtime-bot"} {
		if _, ok := compose.Services[name]; !ok {
			t.Errorf("compose service %q missing", name)
		}
	}
	if len(compose.Services) != 10 {
		t.Errorf("compose services = %d, want 10", len(compose.Services))
	}

	liveforge := compose.Services["liveforge"]
	if liveforge.Build == nil || liveforge.Build.Context != "../.." {
		t.Errorf("liveforge build = %+v, want context ../..", liveforge.Build)
	}
	if liveforge.Image == "" {
		t.Errorf("liveforge image must be configurable")
	}
	var mountsConfig bool
	for _, volume := range liveforge.Volumes {
		if volume == "./liveforge.example.yaml:/etc/liveforge/liveforge.yaml:ro" {
			mountsConfig = true
		}
	}
	if !mountsConfig {
		t.Errorf("liveforge volumes = %v, want the example config mounted read-only", liveforge.Volumes)
	}
	for _, dependency := range []string{"analyze-backend", "asr-backend", "voice-backend", "chat-bot"} {
		if got := liveforge.dependsOn(t)[dependency]; got != "service_healthy" {
			t.Errorf("liveforge depends_on[%s] condition = %q, want service_healthy", dependency, got)
		}
	}

	analyze := compose.Services["analyze-backend"]
	if analyze.Build == nil || analyze.Build.Context != "./analyze" {
		t.Errorf("analyze-backend build = %+v, want context ./analyze", analyze.Build)
	}
	if analyze.Environment["ANALYZE_MODE"] == "" || analyze.Environment["ANALYZE_PORT"] != "9000" {
		t.Errorf("analyze-backend env = %v", analyze.Environment)
	}
	if !analyze.publishes("9000:9000") {
		t.Errorf("analyze-backend ports = %v, want 9000:9000", analyze.Ports)
	}

	voice := compose.Services["voice-backend"]
	if voice.Build == nil || voice.Build.Context != "./voice" {
		t.Errorf("voice-backend build = %+v, want context ./voice", voice.Build)
	}
	if voice.Environment["VOICE_PORT"] != "9100" {
		t.Errorf("voice-backend env = %v", voice.Environment)
	}
	if !voice.publishes("9100:9100") {
		t.Errorf("voice-backend ports = %v, want 9100:9100", voice.Ports)
	}

	if analyze.Image == "" || voice.Image == "" {
		t.Errorf("analyze-backend and voice-backend must carry configurable image names, got %q and %q", analyze.Image, voice.Image)
	}

	asr := compose.Services["asr-backend"]
	if len(asr.Profiles) != 0 {
		t.Errorf("asr-backend profiles = %v, want the default (unprofiled) stack", asr.Profiles)
	}
	if asr.Build == nil || asr.Build.Context != "./asr" {
		t.Errorf("asr-backend build = %+v, want context ./asr", asr.Build)
	}
	if asr.Image == "" {
		t.Errorf("asr-backend image must be configurable")
	}
	if asr.Environment["ASR_MODE"] == "" || asr.Environment["ASR_PORT"] != "9201" {
		t.Errorf("asr-backend env = %v", asr.Environment)
	}
	for _, key := range []string{
		"WHISPER_BASE_URL", "WHISPER_API_KEY", "WHISPER_MODEL", "WHISPER_LANGUAGE",
		"DEEPGRAM_BASE_URL", "DEEPGRAM_API_KEY", "DEEPGRAM_MODEL", "DEEPGRAM_LANGUAGE",
	} {
		if _, ok := asr.Environment[key]; !ok {
			t.Errorf("asr-backend env missing %s", key)
		}
	}
	if !asr.publishes("9201:9201") {
		t.Errorf("asr-backend ports = %v, want 9201:9201", asr.Ports)
	}
	if asr.Restart == "" {
		t.Errorf("asr-backend must restart with the stack")
	}

	chatBot := compose.Services["chat-bot"]
	if len(chatBot.Profiles) != 0 {
		t.Errorf("chat-bot profiles = %v, want the default (unprofiled) stack", chatBot.Profiles)
	}
	if chatBot.Build == nil || chatBot.Build.Context != "./chatbot" {
		t.Errorf("chat-bot build = %+v, want context ./chatbot", chatBot.Build)
	}
	if chatBot.Image == "" {
		t.Errorf("chat-bot image must be configurable")
	}
	for _, key := range []string{"CHATBOT_MODE", "CHATBOT_PORT", "CHATBOT_API_BASE", "CHATBOT_WEBHOOK_SECRET", "CHATBOT_TOKEN", "CHATBOT_BLOCK_WORDS", "OPENAI_BASE_URL", "OPENAI_API_KEY", "OPENAI_MODEL"} {
		if _, ok := chatBot.Environment[key]; !ok {
			t.Errorf("chat-bot env missing %s", key)
		}
	}
	if chatBot.Environment["CHATBOT_PORT"] != "9400" || chatBot.Environment["CHATBOT_API_BASE"] != "http://liveforge:8090" {
		t.Errorf("chat-bot env = %v, want port 9400 and API base http://liveforge:8090", chatBot.Environment)
	}
	if !chatBot.publishes("9400:9400") {
		t.Errorf("chat-bot ports = %v, want 9400:9400", chatBot.Ports)
	}
	if dep, ok := chatBot.dependsOn(t)["liveforge"]; ok {
		t.Errorf("chat-bot depends_on[liveforge] = %q; liveforge already waits for chat-bot health, so the reverse edge forms a Compose dependency cycle", dep)
	}
	if chatBot.Restart == "" {
		t.Errorf("chat-bot must restart with the stack")
	}

	dub := compose.Services["dub-backend"]
	if len(dub.Profiles) != 1 || dub.Profiles[0] != "multilingual" {
		t.Errorf("dub-backend profiles = %v, want [multilingual]", dub.Profiles)
	}
	if dub.Build == nil || dub.Build.Context != "./dub" {
		t.Errorf("dub-backend build = %+v, want context ./dub", dub.Build)
	}
	if dub.Image == "" {
		t.Errorf("dub-backend image must be configurable")
	}
	if dub.Environment["DUB_MODE"] == "" || dub.Environment["DUB_PORT"] != "9300" {
		t.Errorf("dub-backend env = %v", dub.Environment)
	}
	for _, key := range []string{
		"TTS_BASE_URL", "TTS_API_KEY", "TTS_MODEL", "TTS_VOICE",
		"ELEVENLABS_BASE_URL", "ELEVENLABS_API_KEY", "ELEVENLABS_MODEL_ID", "ELEVENLABS_VOICE_ID",
	} {
		if _, ok := dub.Environment[key]; !ok {
			t.Errorf("dub-backend env missing %s", key)
		}
	}
	if !dub.publishes("9300:9300") {
		t.Errorf("dub-backend ports = %v, want 9300:9300", dub.Ports)
	}

	dubPublisher := compose.Services["dub-publisher"]
	if len(dubPublisher.Profiles) != 1 || dubPublisher.Profiles[0] != "multilingual" {
		t.Errorf("dub-publisher profiles = %v, want [multilingual]", dubPublisher.Profiles)
	}
	if dubPublisher.Build == nil || dubPublisher.Build.Context != "./dub" || dubPublisher.Build.Dockerfile != "Dockerfile.publisher" {
		t.Errorf("dub-publisher build = %+v, want ./dub Dockerfile.publisher", dubPublisher.Build)
	}
	if dubPublisher.Image == "" {
		t.Errorf("dub-publisher image must be configurable")
	}
	if dubPublisher.Environment["DUB_SOURCE_KEY"] != "live/demo" || dubPublisher.Environment["DUB_SUFFIX"] != "@dub-" {
		t.Errorf("dub-publisher env = %v, want source live/demo with suffix @dub-", dubPublisher.Environment)
	}
	if dubPublisher.Environment["DUB_LANGUAGE"] == "" {
		t.Errorf("dub-publisher env = %v, want a default companion language", dubPublisher.Environment)
	}
	if dubPublisher.dependsOn(t)["liveforge"] != "service_started" {
		t.Errorf("dub-publisher depends_on[liveforge] = %q, want service_started", dubPublisher.dependsOn(t)["liveforge"])
	}
	if dubPublisher.dependsOn(t)["dub-backend"] != "service_healthy" {
		t.Errorf("dub-publisher depends_on[dub-backend] = %q, want service_healthy", dubPublisher.dependsOn(t)["dub-backend"])
	}
	if dubPublisher.Restart == "" {
		t.Errorf("dub-publisher must restart when the companion stream drops")
	}

	publisher := compose.Services["publisher"]
	if publisher.Build == nil || publisher.Build.Context != "./publisher" {
		t.Errorf("publisher build = %+v, want context ./publisher", publisher.Build)
	}
	if publisher.Image == "" {
		t.Errorf("publisher image must be configurable")
	}
	if len(publisher.Entrypoint) != 1 || publisher.Entrypoint[0] != "ffmpeg" {
		t.Errorf("publisher entrypoint = %v, want [ffmpeg]", publisher.Entrypoint)
	}
	if len(publisher.Command) == 0 || publisher.Command[len(publisher.Command)-1] != "rtmp://liveforge:1935/live/demo" {
		t.Errorf("publisher command = %v, want final argument rtmp://liveforge:1935/live/demo", publisher.Command)
	}
	realTime := false
	for _, token := range publisher.Command {
		if token == "-re" {
			realTime = true
		}
	}
	if !realTime {
		t.Errorf("publisher command = %v, want -re to pace real-time publishing", publisher.Command)
	}
	if publisher.dependsOn(t)["liveforge"] != "service_started" {
		t.Errorf("publisher depends_on[liveforge] = %q, want service_started", publisher.dependsOn(t)["liveforge"])
	}
	if publisher.Restart == "" {
		t.Errorf("publisher must restart when the RTMP connection drops")
	}

	pipecat := compose.Services["pipecat-bot"]
	if len(pipecat.Profiles) != 1 || pipecat.Profiles[0] != "pipecat" {
		t.Errorf("pipecat-bot profiles = %v, want [pipecat]", pipecat.Profiles)
	}
	if pipecat.Build == nil || pipecat.Build.Context != "./voice" || pipecat.Build.Dockerfile != "Dockerfile.pipecat" {
		t.Errorf("pipecat-bot build = %+v, want ./voice Dockerfile.pipecat", pipecat.Build)
	}
	for _, key := range []string{"LIVEFORGE_BASE_URL", "TWILIO_AUTH_TOKEN", "DEEPGRAM_API_KEY", "GOOGLE_API_KEY", "CARTESIA_API_KEY"} {
		if _, ok := pipecat.Environment[key]; !ok {
			t.Errorf("pipecat-bot env missing %s", key)
		}
	}
	if pipecat.Environment["LIVEFORGE_BASE_URL"] != "http://liveforge:8090" {
		t.Errorf("pipecat-bot LIVEFORGE_BASE_URL = %q, want http://liveforge:8090", pipecat.Environment["LIVEFORGE_BASE_URL"])
	}
	if _, ok := pipecat.dependsOn(t)["liveforge"]; !ok {
		t.Errorf("pipecat-bot must depend on liveforge")
	}

	realtime := compose.Services["realtime-bot"]
	if len(realtime.Profiles) != 1 || realtime.Profiles[0] != "realtime" {
		t.Errorf("realtime-bot profiles = %v, want [realtime]", realtime.Profiles)
	}
	if realtime.Build == nil || realtime.Build.Context != "./voice" || realtime.Build.Dockerfile != "Dockerfile.realtime" {
		t.Errorf("realtime-bot build = %+v, want ./voice Dockerfile.realtime", realtime.Build)
	}
	if realtime.Image == "" {
		t.Errorf("realtime-bot image must be configurable")
	}
	for _, key := range []string{
		"LIVEFORGE_BASE_URL",
		"TWILIO_ACCOUNT_SID",
		"TWILIO_AUTH_TOKEN",
		"REALTIME_PROVIDER",
		"OPENAI_API_KEY",
		"OPENAI_REALTIME_MODEL",
		"GOOGLE_API_KEY",
		"GEMINI_LIVE_MODEL",
		"GEMINI_LIVE_VOICE",
		"VOICE_AGENT_INSTRUCTION",
		"VOICE_AGENT_GREETING",
	} {
		if _, ok := realtime.Environment[key]; !ok {
			t.Errorf("realtime-bot env missing %s", key)
		}
	}
	if realtime.Environment["LIVEFORGE_BASE_URL"] != "http://liveforge:8090" {
		t.Errorf("realtime-bot LIVEFORGE_BASE_URL = %q, want http://liveforge:8090", realtime.Environment["LIVEFORGE_BASE_URL"])
	}
	if realtime.Environment["PIPECAT_PORT"] != "9200" {
		t.Errorf("realtime-bot PIPECAT_PORT = %q, want 9200", realtime.Environment["PIPECAT_PORT"])
	}
	if !realtime.publishes("9202:9200") {
		t.Errorf("realtime-bot ports = %v, want 9202:9200", realtime.Ports)
	}
	if _, ok := realtime.dependsOn(t)["liveforge"]; !ok {
		t.Errorf("realtime-bot must depend on liveforge")
	}
	if realtime.Restart == "" {
		t.Errorf("realtime-bot must restart with the stack")
	}

	// Every build context must contain the referenced Dockerfile so the stack
	// stays buildable when the compose file is edited.
	for name, service := range compose.Services {
		if service.Build == nil {
			continue
		}
		dockerfile := service.Build.Dockerfile
		if dockerfile == "" {
			dockerfile = "Dockerfile"
		}
		path := filepath.Join(aiExampleDir, service.Build.Context, dockerfile)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("service %s Dockerfile %s: %v", name, path, err)
		}
	}
	for _, file := range []string{
		"analyze/Dockerfile",
		"analyze/analyze_backend.py",
		"asr/Dockerfile",
		"asr/asr_backend.py",
		"chatbot/Dockerfile",
		"chatbot/chat_bot.py",
		"dub/Dockerfile",
		"dub/Dockerfile.publisher",
		"dub/dub_backend.py",
		"dub/dub_publisher.py",
		"reframe/Dockerfile",
		"reframe/reframe_backend.py",
		"voice/Dockerfile",
		"voice/Dockerfile.pipecat",
		"voice/Dockerfile.realtime",
		"voice/voice_backend.py",
		"voice/websocket_mini.py",
		"voice/pipecat_twilio_bot.py",
		"voice/requirements-pipecat.txt",
		"voice/pipecat_realtime_bot.py",
		"voice/requirements-realtime.txt",
		"liveforge.Dockerfile",
		"publisher/Dockerfile",
		".env.example",
	} {
		if _, err := os.Stat(filepath.Join(aiExampleDir, file)); err != nil {
			t.Errorf("example file %s: %v", file, err)
		}
	}

	// The example config must point at services that the compose stack
	// actually runs and publishes.
	cfg, err := Load(filepath.Join(aiExampleDir, "liveforge.example.yaml"))
	if err != nil {
		t.Fatalf("Load example config: %v", err)
	}
	endpoints := []struct {
		field string
		raw   string
	}{
		{"analyze.endpoint", cfg.Analyze.Endpoint},
		{"voiceai.endpoint", cfg.VoiceAI.Endpoint},
		{"chat.moderation.endpoint", cfg.Chat.Moderation.Endpoint},
	}
	for _, endpoint := range cfg.Notify.HTTP.Endpoints {
		endpoints = append(endpoints, struct {
			field string
			raw   string
		}{"notify.http.endpoint", endpoint.URL})
	}
	for _, backend := range cfg.Analyze.Backends {
		if backend.Endpoint == "" {
			continue
		}
		endpoints = append(endpoints, struct {
			field string
			raw   string
		}{"analyze.backends[" + backend.Name + "].endpoint", backend.Endpoint})
	}
	// The dubbing publisher reaches LiveForge and the dub backend by service
	// name, so its URLs must use published service ports too.
	for _, key := range []string{"DUB_API_BASE", "DUB_RTMP_BASE", "DUB_BACKEND_URL"} {
		endpoints = append(endpoints, struct {
			field string
			raw   string
		}{"dub-publisher." + key, compose.Services["dub-publisher"].Environment[key]})
	}
	for _, endpoint := range endpoints {
		host, port := composeHostPort(t, endpoint.raw, endpoint.field)
		service, ok := compose.Services[host]
		if !ok {
			t.Errorf("%s host %q is not a compose service", endpoint.field, host)
			continue
		}
		if !service.publishes(port + ":" + port) {
			t.Errorf("%s port %s is not published by compose service %q (ports %v)", endpoint.field, port, host, service.Ports)
		}
	}
}
