package guardrails

import (
	"encoding/json"
	"slices"
)

// TemplateCustom is the template of a guardrail with the admin's own rules.
const TemplateCustom = "custom"

// Template is a ready-made guardrail. Nothing is stored until an admin sets one
// up; every default only records.
type Template struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Does  string          `json:"does"`
	Miss  string          `json:"misses"`
	Rules json.RawMessage `json:"rules"`
}

var templates = []Template{
	{ID: "pii", Name: "Personal data",
		Does:  "Finds email addresses, card numbers, US social security numbers, phone numbers and IP addresses.",
		Miss:  "names, postal addresses, other countries' ID numbers, or text inside images and files.",
		Rules: json.RawMessage(`[{"type":"pii","action":"audit"}]`)},
	{ID: "secrets", Name: "Secrets and API keys",
		Does:  "Finds AWS, GitHub, GitLab, Slack, OpenAI, Anthropic, Google and Stripe keys, zapway keys, JWTs and private keys.",
		Miss:  "passwords, other services' keys, or a secret that is encoded or split up.",
		Rules: json.RawMessage(`[{"type":"secrets","action":"audit"}]`)},
	{ID: "blocked_words", Name: "Blocked words",
		Does:  "Finds the words and phrases you list, whole words only, in any case.",
		Miss:  "misspellings, other spellings, translations or synonyms.",
		Rules: json.RawMessage(`[{"type":"blocked_words","action":"audit","words":[]}]`)},
	{ID: "prompt_injection", Name: "Prompt-injection phrases",
		Does:  "Finds a fixed list of known phrases such as \"ignore previous instructions\".",
		Miss:  "reworded or translated attacks. Only known English wording is caught.",
		Rules: json.RawMessage(`[{"type":"prompt_injection","action":"audit","on":"input"}]`)},
	{ID: "max_size", Name: "Maximum size",
		Does:  "Stops or records requests and replies over an estimated number of tokens.",
		Miss:  "the size of images and files, which are not counted. The size of text is an estimate from its length.",
		Rules: json.RawMessage(`[{"type":"max_tokens","action":"audit","limit":8000,"on":"input"}]`)},
	{ID: "code", Name: "Code in replies",
		Does:  "Finds code blocks fenced with ``` or ~~~ in replies.",
		Miss:  "code written without a fence, such as inline or indented code.",
		Rules: json.RawMessage(`[{"type":"code","action":"audit"}]`)},
	{ID: "links", Name: "Links outside an allowed list",
		Does:  "Finds web addresses whose host is not one of your domains or a subdomain of one.",
		Miss:  "addresses without http, https, ftp or www, or where a shortened link on an allowed domain leads.",
		Rules: json.RawMessage(`[{"type":"links","action":"audit","domains":[]}]`)},
	{ID: "json", Name: "Reply must be valid JSON",
		Does:  "Flags a reply that is not one JSON value, including JSON wrapped in a code fence. A reply that only calls tools passes.",
		Miss:  "valid JSON of the wrong shape.",
		Rules: json.RawMessage(`[{"type":"json","action":"audit"}]`)},
}

// Templates lists the ready-made guardrails.
func Templates() []Template { return slices.Clone(templates) }

// KnownTemplate reports whether id is a ready-made guardrail or TemplateCustom.
func KnownTemplate(id string) bool {
	return id == TemplateCustom || slices.ContainsFunc(templates, func(t Template) bool { return t.ID == id })
}
