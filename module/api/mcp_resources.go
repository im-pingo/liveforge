package api

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

const (
	mcpResourceMIMETypeJSON      = "application/json"
	mcpResourceStreams           = "liveforge://streams"
	mcpResourceStreamsPrefix     = "liveforge://streams/"
	mcpResourceTranscriptsPrefix = "liveforge://transcripts/"
	mcpResourceCaptures          = "liveforge://captures"
	mcpResourceCapturesPrefix    = "liveforge://captures/"
	mcpResourceStreamTemplate    = "liveforge://streams/{+key}"
	mcpTranscriptTemplate        = "liveforge://transcripts/{+stream_key}"
	mcpCaptureTemplate           = "liveforge://captures/{id}"
	mcpResourceStreamsMaxItems   = mcpDefaultStreamLimit
)

// addMCPResources registers the read-only resources that mirror the read tools.
// Resources are JSON documents so clients can cache and re-read them without
// spending tool calls; notifications/resources/updated fires when the
// underlying state changes.
func addMCPResources(srv *mcp.Server, s *core.Server) {
	srv.AddResource(&mcp.Resource{
		URI:         mcpResourceStreams,
		Name:        "streams",
		Title:       "Live streams",
		Description: "Live streams known to this node with state, codecs, publisher, subscriber counts, GOP summary, and live statistics. Same fields as liveforge_list_streams, capped at 50 streams.",
		MIMEType:    mcpResourceMIMETypeJSON,
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		streams := filteredStreams(s.StreamHub(), "")
		out := mcpListStreamsOutput{
			Total:   len(streams),
			Streams: make([]StreamInfo, 0, min(len(streams), mcpResourceStreamsMaxItems)),
		}
		for _, stream := range streams {
			if len(out.Streams) >= mcpResourceStreamsMaxItems {
				break
			}
			out.Streams = append(out.Streams, buildStreamInfo(stream, true))
		}
		return mcpJSONResource(req.Params.URI, out)
	})

	srv.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: mcpResourceStreamTemplate,
		Name:        "stream",
		Title:       "Stream detail",
		Description: "Detailed state for one stream key, for example liveforge://streams/live/stream1. Same fields as liveforge_get_stream.",
		MIMEType:    mcpResourceMIMETypeJSON,
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		key, ok := mcpResourceSuffix(req.Params.URI, mcpResourceStreamsPrefix)
		if !ok {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		stream, found := s.StreamHub().Find(key)
		if !found || stream.State() == core.StreamStateDestroying {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		return mcpJSONResource(req.Params.URI, buildStreamInfo(stream, true))
	})

	if reader, ok := s.ModuleByName("transcript").(core.TranscriptReader); ok {
		srv.AddResourceTemplate(&mcp.ResourceTemplate{
			URITemplate: mcpTranscriptTemplate,
			Name:        "transcript",
			Title:       "Stream transcript",
			Description: "Rolling transcript retained for one stream key, for example liveforge://transcripts/live/stream1. Same fields as liveforge_get_transcript with default limits.",
			MIMEType:    mcpResourceMIMETypeJSON,
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			key, ok := mcpResourceSuffix(req.Params.URI, mcpResourceTranscriptsPrefix)
			if !ok {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			result, err := reader.Transcript(key, 0, 0, "", 0)
			if err != nil {
				return nil, err
			}
			return mcpJSONResource(req.Params.URI, result)
		})
	}

	captureModule := s.ModuleByName("capture")
	if catalog, ok := captureModule.(core.CaptureCatalog); ok {
		srv.AddResource(&mcp.Resource{
			URI:         mcpResourceCaptures,
			Name:        "captures",
			Title:       "Capture artifacts",
			Description: "Retained snapshot and clip artifacts newest first, with stream key, state, content type, size, duration, and the management content path. Same fields as liveforge_list_captures.",
			MIMEType:    mcpResourceMIMETypeJSON,
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			artifacts := catalog.CaptureArtifacts(mcpDefaultViewLimit)
			return mcpJSONResource(req.Params.URI, mcpListCapturesOutput{Total: len(artifacts), Artifacts: artifacts})
		})
	}
	if lookup, ok := captureModule.(core.CaptureLookup); ok {
		srv.AddResourceTemplate(&mcp.ResourceTemplate{
			URITemplate: mcpCaptureTemplate,
			Name:        "capture",
			Title:       "Capture artifact",
			Description: "One retained capture artifact by ID, for example liveforge://captures/cap_0011223344556677. Same fields as a liveforge_list_captures entry.",
			MIMEType:    mcpResourceMIMETypeJSON,
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			id, ok := mcpResourceSuffix(req.Params.URI, mcpResourceCapturesPrefix)
			if !ok {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			artifact, found := lookup.CaptureArtifact(id)
			if !found {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			return mcpJSONResource(req.Params.URI, artifact)
		})
	}
}

func mcpJSONResource(uri string, value any) (*mcp.ReadResourceResult, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{{
			URI:      uri,
			MIMEType: mcpResourceMIMETypeJSON,
			Text:     string(data),
		}},
	}, nil
}

// mcpResourceSuffix extracts the decoded identifier after prefix from a
// resource URI built with the {+name} reserved-expansion template operator.
func mcpResourceSuffix(uri, prefix string) (string, bool) {
	if !strings.HasPrefix(uri, prefix) {
		return "", false
	}
	raw := strings.TrimPrefix(uri, prefix)
	if raw == "" {
		return "", false
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil || decoded == "" {
		return "", false
	}
	return decoded, true
}
