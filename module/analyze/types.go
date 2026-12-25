package analyze

import (
	"encoding/base64"
	"encoding/json"
	"path"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

const jobSchemaVersion = 1
const streamSchemaVersion = 2

// job is the bounded encoded-frame payload posted to an external analysis
// backend. LiveForge never decodes media in-process. In stream mode the same
// shape is sent as one WebSocket message with Type "window".
type job struct {
	Type                string    `json:"type,omitempty"`
	SchemaVersion       int       `json:"schema_version"`
	JobID               string    `json:"job_id"`
	StreamKey           string    `json:"stream_key"`
	PublisherID         string    `json:"publisher_id,omitempty"`
	StreamInstanceID    uint64    `json:"stream_instance_id"`
	PublisherGeneration uint64    `json:"publisher_generation"`
	Window              jobWindow `json:"window"`
	Video               *jobTrack `json:"video,omitempty"`
	Audio               *jobTrack `json:"audio,omitempty"`
	MediaBytes          int64     `json:"-"`
	SessionID           string    `json:"session_id,omitempty"`
	Backend             string    `json:"backend,omitempty"`
	Sampling            string    `json:"sampling,omitempty"`
	Format              string    `json:"format,omitempty"`
	AudioFormat         string    `json:"audio_format,omitempty"`

	// endpoint and headers carry per-session delivery settings resolved from
	// the selected backend. They are never serialized into the job.
	endpoint string
	headers  map[string]string
}

// streamStart is the first message of a streaming analysis session. A backend
// that reconnects may receive a repeated start for the same session_id and
// should treat it as a resume.
type streamStart struct {
	Type                   string `json:"type"`
	SchemaVersion          int    `json:"schema_version"`
	SessionID              string `json:"session_id"`
	StreamKey              string `json:"stream_key"`
	PublisherID            string `json:"publisher_id,omitempty"`
	StreamInstanceID       uint64 `json:"stream_instance_id"`
	PublisherGeneration    uint64 `json:"publisher_generation"`
	IntervalMS             int64  `json:"interval_ms"`
	Video                  bool   `json:"video"`
	Audio                  bool   `json:"audio"`
	Backend                string `json:"backend,omitempty"`
	Sampling               string `json:"sampling,omitempty"`
	Format                 string `json:"format,omitempty"`
	AudioFormat            string `json:"audio_format,omitempty"`
	VideoCodec             string `json:"video_codec,omitempty"`
	AudioCodec             string `json:"audio_codec,omitempty"`
	VideoSequenceHeaderB64 string `json:"video_sequence_header_b64,omitempty"`
	AudioSequenceHeaderB64 string `json:"audio_sequence_header_b64,omitempty"`
	SampleRate             int    `json:"sample_rate,omitempty"`
	Channels               int    `json:"channels,omitempty"`
}

// streamEventMessage is a backend response on the streaming connection.
type streamEventMessage struct {
	Type   string          `json:"type"`
	JobID  string          `json:"job_id,omitempty"`
	Window *jobWindow      `json:"window,omitempty"`
	Events []analysisEvent `json:"events"`
	GenAI  json.RawMessage `json:"gen_ai,omitempty"`
}

type jobWindow struct {
	StartMS int64 `json:"start_ms"`
	EndMS   int64 `json:"end_ms"`
}

type jobTrack struct {
	Codec             string     `json:"codec"`
	Format            string     `json:"format,omitempty"`
	SequenceHeaderB64 string     `json:"sequence_header_b64,omitempty"`
	SampleRate        int        `json:"sample_rate,omitempty"`
	Channels          int        `json:"channels,omitempty"`
	Frames            []jobFrame `json:"frames"`
}

type jobFrame struct {
	Type       string `json:"type,omitempty"`
	DTSMS      int64  `json:"dts_ms"`
	PTSMS      int64  `json:"pts_ms"`
	PayloadB64 string `json:"payload_b64"`
}

// trackInfo carries the startup metadata that a backend needs to decode a job.
type trackInfo struct {
	VideoSequenceHeader []byte
	AudioSequenceHeader []byte
	SampleRate          int
	Channels            int
	VideoCodec          avframe.CodecType
	AudioCodec          avframe.CodecType
}

// builder accumulates one bounded window. Video windows start at a keyframe;
// audio-only windows start on the first audio frame.
type builder struct {
	info       trackInfo
	policy     samplingPolicy
	videoCodec avframe.CodecType
	audioCodec avframe.CodecType
	startDTS   int64
	endDTS     int64
	rawBytes   int64
	frameCount int
	speech     bool
	video      *jobTrack
	audio      *jobTrack
}

func newBuilder(first *avframe.AVFrame, info trackInfo, policy samplingPolicy) *builder {
	b := &builder{info: info, policy: policy, startDTS: first.DTS, endDTS: first.DTS}
	b.add(first)
	return b
}

// newBuilderWithPayload opens a window with an already packaged payload, such
// as a decoded JPEG image or 16 kHz PCM audio.
func newBuilderWithPayload(first *avframe.AVFrame, payload []byte, info trackInfo, policy samplingPolicy) *builder {
	b := &builder{info: info, policy: policy, startDTS: first.DTS, endDTS: first.DTS}
	b.addPayload(first, payload, int64(len(payload)))
	return b
}

func (b *builder) add(frame *avframe.AVFrame) {
	b.addPayload(frame, frame.Payload, int64(len(frame.Payload)))
}

func (b *builder) addPayload(frame *avframe.AVFrame, payload []byte, mediaBytes int64) {
	encoded := jobFrame{
		DTSMS:      frame.DTS,
		PTSMS:      frame.PTS,
		PayloadB64: encodeBase64(payload),
	}
	if frame.MediaType.IsVideo() {
		if b.video == nil {
			b.videoCodec = frame.Codec
			if b.policy.format == config.AnalyzeFormatJPEG {
				b.video = &jobTrack{Codec: jpegCodecName, Format: config.AnalyzeFormatJPEG}
			} else {
				b.video = &jobTrack{
					Codec:             frame.Codec.String(),
					SequenceHeaderB64: encodeBase64(b.info.VideoSequenceHeader),
				}
			}
		}
		if b.policy.format == config.AnalyzeFormatJPEG {
			encoded.Type = "image"
		} else {
			encoded.Type = frameTypeString(frame.FrameType)
		}
		b.video.Frames = append(b.video.Frames, encoded)
	} else {
		if b.audio == nil {
			b.audioCodec = frame.Codec
			if b.policy.audioFormat == config.AnalyzeAudioFormatPCM16K {
				b.audio = &jobTrack{
					Codec:      pcm16kCodecName,
					Format:     config.AnalyzeAudioFormatPCM16K,
					SampleRate: pcm16kSampleRate,
					Channels:   pcm16kChannels,
				}
			} else {
				b.audio = newAudioTrack(frame.Codec, b.info)
			}
		}
		b.audio.Frames = append(b.audio.Frames, encoded)
	}
	b.rawBytes += mediaBytes
	b.frameCount++
	if frame.DTS > b.endDTS {
		b.endDTS = frame.DTS
	}
}

func newAudioTrack(codec avframe.CodecType, info trackInfo) *jobTrack {
	return &jobTrack{
		Codec:             codec.String(),
		SequenceHeaderB64: encodeBase64(info.AudioSequenceHeader),
		SampleRate:        info.SampleRate,
		Channels:          info.Channels,
	}
}

func (b *builder) full(cfg *config.AnalyzeConfig) bool {
	return b.rawBytes >= cfg.MaxJobBytes || b.frameCount >= cfg.MaxFrames
}

func (b *builder) build(id, key, publisherID string, instanceID, generation uint64) *job {
	j := &job{
		SchemaVersion:       jobSchemaVersion,
		JobID:               id,
		StreamKey:           key,
		PublisherID:         publisherID,
		StreamInstanceID:    instanceID,
		PublisherGeneration: generation,
		Window:              jobWindow{StartMS: b.startDTS, EndMS: b.endDTS},
		MediaBytes:          b.rawBytes,
	}
	if b.video != nil && len(b.video.Frames) > 0 {
		j.Video = b.video
	}
	if b.audio != nil && len(b.audio.Frames) > 0 {
		j.Audio = b.audio
	}
	return j
}

func (j *job) hasMedia() bool {
	return (j.Video != nil && len(j.Video.Frames) > 0) || (j.Audio != nil && len(j.Audio.Frames) > 0)
}

func frameTypeString(t avframe.FrameType) string {
	switch t {
	case avframe.FrameTypeKeyframe:
		return "keyframe"
	case avframe.FrameTypeInterframe:
		return "interframe"
	default:
		return ""
	}
}

func encodeBase64(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(data)
}

// matchPattern checks a complete stream key against the same glob semantics as
// the record and DVR modules.
func matchPattern(pattern, key string) bool {
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, _ := path.Match(pattern, key)
	return matched
}
