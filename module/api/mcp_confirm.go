package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpConfirmInputID = "confirm"

var (
	errMCPConfirmationDeclined = errors.New("confirmation declined: the action was not performed")
	errMCPConfirmationInvalid  = errors.New("confirmation could not be verified; the action was not performed")
)

// mcpConfirmationState binds a pending confirmation to one action and target so
// a retry for another call cannot reuse it. The state is deterministic and
// stateless, as required by servers without per-request session state.
func mcpConfirmationState(action, target string) string {
	sum := sha256.Sum256([]byte("liveforge-mcp-confirm\x00" + action + "\x00" + target))
	return "confirm:" + hex.EncodeToString(sum[:16])
}

// mcpAwaitConfirmation implements the multi-round-trip (MRTR) confirmation
// handshake for destructive or open-world tools. On the first round it returns
// an input-required result carrying an elicitation request; on the retry it
// verifies the echoed request state and the client's answer. Only an explicit
// "accept" lets the caller proceed.
func mcpAwaitConfirmation(req *mcp.CallToolRequest, tool, target, message string) (bool, *mcp.CallToolResult, error) {
	state := mcpConfirmationState(tool, target)
	if req == nil || req.Params == nil {
		return false, nil, errMCPConfirmationInvalid
	}
	if len(req.Params.InputResponses) == 0 && req.Params.RequestState == "" {
		return false, &mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{
				mcpConfirmInputID: &mcp.ElicitParams{
					Mode:    "form",
					Message: message,
				},
			},
			RequestState: state,
		}, nil
	}
	if req.Params.RequestState != state {
		return false, nil, errMCPConfirmationInvalid
	}
	response, ok := req.Params.InputResponses[mcpConfirmInputID]
	if !ok {
		return false, nil, errMCPConfirmationDeclined
	}
	result, ok := response.(*mcp.ElicitResult)
	if !ok || result == nil || result.Action != "accept" {
		return false, nil, errMCPConfirmationDeclined
	}
	return true, nil, nil
}
