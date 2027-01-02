package driver

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const defaultPacket = `{{.Envelope.Question}}{{with .Envelope.Items}}
{{range .}}
- {{.Label}} ({{.ID}}){{with .Detail}}: {{.}}{{end}}{{with .Consequence}} Consequence: {{.}}{{end}}{{if .Recommended}} [recommended]{{end}}{{end}}{{end}}{{with .Recommendation}}

Recommendation: {{.}}{{end}}{{with .Envelope.Default}}

Default: {{.}}{{end}}{{with .SubjectURL}}

Subject: {{.}}{{end}}
`

type packetData struct {
	types.DeliverRequest
	Topic, Key, SubjectURL, Recommendation, ResolveCommand string
}

func packetFields(req types.DeliverRequest) packetData {
	data := packetData{DeliverRequest: req, Topic: req.Judged.Topic, Recommendation: req.Envelope.Recommendation}
	if req.Envelope.Subject != nil {
		data.Key = req.Envelope.Subject.Key
		data.SubjectURL = req.Envelope.Subject.URL
	}
	if data.Topic == "" {
		data.Topic = strings.TrimSpace(strings.SplitN(req.Envelope.Question, "\n", 2)[0])
	}
	if data.Recommendation == "" {
		data.Recommendation = req.Judged.Recommendation
	}
	if req.AnswerToken != "" {
		// Escalation IDs are generated locally and answer tokens are encoded
		// random bytes. Quote both so the result can be copied into a shell.
		data.ResolveCommand = "acdm resolve " + shellWord(req.EscalationID) + " --token " + shellWord(req.AnswerToken)
	}
	return data
}

func shellWord(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.", r))
	}) == -1 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// ValidateTemplates checks the configured inline driver templates without
// requiring an envelope with any particular evidence fields.
func ValidateTemplates(options map[string]any) error {
	for _, name := range []string{"packet_template", "title_template"} {
		if value, exists := options[name]; exists {
			source, ok := value.(string)
			if !ok {
				return fmt.Errorf("%s must be a string", name)
			}
			if _, err := packetTemplate(name, source); err != nil {
				return err
			}
		}
	}
	return nil
}

func packetTemplate(name, source string) (*template.Template, error) {
	compiled, err := template.New(name).Option("missingkey=error").Parse(source)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid %s", types.ErrPermanent, name)
	}
	return compiled, nil
}

func render(name, source string, data packetData) (string, error) {
	compiled, err := packetTemplate(name, source)
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	if err := compiled.Execute(&body, data); err != nil {
		return "", fmt.Errorf("%w: cannot execute %s", types.ErrPermanent, name)
	}
	return body.String(), nil
}

// RenderPacket renders a project or channel template and appends the stable
// delivery marker. The marker travels with the packet for timeout recovery.
func RenderPacket(req types.DeliverRequest) (string, error) {
	data := packetFields(req)
	packet := req.RenderedPacket
	source := option(req.Options, "packet_template")
	if packet == "" || source != "" {
		if source == "" {
			source = defaultPacket
		}
		var err error
		packet, err = render("packet_template", source, data)
		if err != nil {
			return "", err
		}
	}
	packet = strings.TrimSpace(packet)
	if req.Envelope.ApprovalRequirement != "" {
		packet += "\n\nFresh human decision required: " + req.Envelope.ApprovalRequirement
	}
	if data.ResolveCommand != "" && !strings.Contains(packet, data.ResolveCommand) {
		packet += "\n\nTo record the decision, run `" + data.ResolveCommand + "`."
	}
	if req.DeliveryID != "" && !hasMarker(packet, req.DeliveryID) {
		packet += "\n\n" + deliveryMarker(req.DeliveryID)
	}
	return packet, nil
}

func deliveryMarker(id string) string { return "acdm delivery_id: " + id }

func hasMarker(body, id string) bool {
	if id == "" {
		return false
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == deliveryMarker(id) {
			return true
		}
	}
	return false
}
