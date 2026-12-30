package aigc

import (
	"strings"

	"github.com/im-pingo/liveforge/core"
)

// TemplateEUAIActArt50 is the preset identifier for the EU AI Act Article 50
// transparency wording.
const TemplateEUAIActArt50 = "eu-ai-act-art50"

// Template is an operator-facing disclosure preset. It fills the label and
// explicit disclosure text of a declaration; applying a preset never
// overrides fields the operator set explicitly, and a preset is not a
// compliance guarantee.
type Template struct {
	ID          string `json:"id"`
	Regulation  string `json:"regulation"`
	Description string `json:"description"`
	Label       string `json:"label"`
	Disclosure  string `json:"disclosure"`
}

var templates = []Template{
	{
		ID:         TemplateEUAIActArt50,
		Regulation: "EU AI Act Article 50",
		Description: "Preset label and explicit disclosure wording for transparency obligations " +
			"on synthetic content. A starting point for operators, not a compliance guarantee; " +
			"review the wording for your content and jurisdiction.",
		Label:      "AI-generated",
		Disclosure: "This content has been artificially generated or manipulated.",
	},
}

// Templates returns a copy of the available disclosure presets.
func Templates() []Template {
	return append([]Template(nil), templates...)
}

// FindTemplate looks up a preset by identifier, ignoring case and surrounding
// whitespace. It returns the canonical preset.
func FindTemplate(id string) (Template, bool) {
	normalized := strings.ToLower(strings.TrimSpace(id))
	for _, tpl := range templates {
		if tpl.ID == normalized {
			return tpl, true
		}
	}
	return Template{}, false
}

// ApplyTemplate resolves meta.Template to a known preset, canonicalizes its
// identifier, and fills Label and Disclosure when they are empty. It returns
// false and leaves meta unchanged when the template is unknown.
func ApplyTemplate(meta *core.AIGCMetadata) bool {
	if meta == nil {
		return false
	}
	tpl, ok := FindTemplate(meta.Template)
	if !ok {
		return false
	}
	meta.Template = tpl.ID
	if strings.TrimSpace(meta.Label) == "" {
		meta.Label = tpl.Label
	}
	if strings.TrimSpace(meta.Disclosure) == "" {
		meta.Disclosure = tpl.Disclosure
	}
	return true
}
