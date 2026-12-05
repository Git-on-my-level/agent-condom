# Review {{.Topic}}

{{.Envelope.Question}}

{{with .SubjectURL}}[Open the review subject]({{.}}){{end}}

{{with .Recommendation}}## Recommendation

{{.}}{{end}}

{{with index .Envelope.Evidence "renders"}}## Renders

{{range .}}- {{.}}
{{end}}{{end}}

{{with .Envelope.Default}}Default if unanswered: {{.}}{{end}}

{{with .ResolveCommand}}Record your decision using `{{.}}`.{{end}}
