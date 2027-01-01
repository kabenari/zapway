// Package bedrock checks text with Amazon Bedrock Guardrails' ApplyGuardrail
// (WI-80).
package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/zapway/zapway/internal/awssign"
	"github.com/zapway/zapway/internal/guardcheck"
)

// The allow-lists: none of these can change the host or leave its part of the
// path.
var (
	regionPattern  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	idPattern      = regexp.MustCompile(`^([a-z0-9]{1,64}|arn:aws(-[a-z]+)*:bedrock:[a-z0-9-]{1,20}:[0-9]{12}:guardrail/[a-z0-9]{1,64})$`)
	versionPattern = regexp.MustCompile(`^(DRAFT|[1-9][0-9]{0,7})$`)
)

func init() {
	guardcheck.Register(guardcheck.Kind{
		ID: "bedrock", Name: "Amazon Bedrock Guardrails", Outside: true, CanHide: true,
		Docs:   "https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ApplyGuardrail.html",
		Does:   "Sends the text to Amazon Bedrock in your AWS account, which applies a guardrail you made there: it blocks, or hides personal data.",
		Misses: "what your Bedrock guardrail does not cover. Record only keeps that it intervened, not why.",
		Fields: []guardcheck.Field{
			{Name: "region", Label: "Region", Type: guardcheck.FieldText, Required: true, Destination: true, Help: "Such as us-east-1."},
			{Name: "guardrail_id", Label: "Guardrail ID or ARN", Type: guardcheck.FieldText, Required: true, Destination: true},
			{Name: "version", Label: "Version", Type: guardcheck.FieldText, Required: true, Default: "DRAFT", Help: "A version number, or DRAFT."},
			{Name: "access_key_id", Label: "Access key ID", Type: guardcheck.FieldSecret, Required: true,
				Help: "Of an identity allowed bedrock:ApplyGuardrail."},
			{Name: "secret_access_key", Label: "Secret access key", Type: guardcheck.FieldSecret, Required: true},
			{Name: "session_token", Label: "Session token", Type: guardcheck.FieldSecret, Help: "Only for temporary credentials, which expire."},
		},
		Receiver: func(s map[string]string) string { return "Amazon Bedrock Guardrails in " + s["region"] },
		New:      newChecker,
	})
}

type checker struct {
	url, region string
	creds       aws.Credentials
	signer      *v4.Signer
	client      *http.Client
}

func newChecker(c guardcheck.Config) (guardcheck.Checker, error) {
	region, id, version := c.Settings["region"], c.Settings["guardrail_id"], c.Settings["version"]
	b := &checker{region: region, signer: v4.NewSigner(), client: c.Env.HTTP, creds: aws.Credentials{
		AccessKeyID: c.Secrets["access_key_id"], SecretAccessKey: c.Secrets["secret_access_key"], SessionToken: c.Secrets["session_token"]}}
	switch {
	case !regionPattern.MatchString(region):
		return nil, errors.New("region must be an AWS region such as us-east-1")
	case !idPattern.MatchString(id):
		return nil, errors.New("guardrail_id must be a guardrail id or ARN")
	case !versionPattern.MatchString(version):
		return nil, errors.New("version must be a number or DRAFT")
	case b.creds.AccessKeyID == "" || b.creds.SecretAccessKey == "":
		return nil, errors.New("access_key_id and secret_access_key are required")
	}
	// An ARN is one path segment, with ":" written as %3A like the AWS SDKs do.
	escaped := strings.ReplaceAll(url.PathEscape(id), ":", "%3A")
	b.url = "https://bedrock-runtime." + region + ".amazonaws.com/guardrail/" + escaped + "/version/" + version + "/apply"
	return b, nil
}

// Check implements guardcheck.Checker.
func (b *checker) Check(ctx context.Context, r guardcheck.Request) (guardcheck.Verdict, error) {
	var none guardcheck.Verdict
	source := "INPUT"
	if r.Direction == guardcheck.DirReply {
		source = "OUTPUT"
	}
	type text struct {
		Text string `json:"text"`
	}
	content := make([]map[string]text, len(r.Texts))
	for i, t := range r.Texts {
		content[i] = map[string]text{"text": {t}}
	}
	req, body, err := guardcheck.NewJSONRequest(ctx, b.url, map[string]any{"source": source, "content": content})
	if err != nil {
		return none, err
	}
	if err := awssign.Sign(ctx, b.signer, req, b.creds, body, "bedrock", b.region, time.Now()); err != nil {
		return none, guardcheck.FailOther
	}
	raw, err := guardcheck.Send(b.client, req)
	if err != nil {
		return none, err
	}
	return read(raw, len(r.Texts))
}

// read takes the verdict of a reply for n texts. Bedrock's own canned message
// is never used as text.
func read(raw []byte, n int) (guardcheck.Verdict, error) {
	var reply struct {
		Action      string          `json:"action"`
		Assessments json.RawMessage `json:"assessments"`
		Outputs     []struct {
			Text *string `json:"text"`
		} `json:"outputs"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return guardcheck.Verdict{}, guardcheck.FailAnswer
	}
	switch reply.Action {
	case "NONE":
		return guardcheck.Verdict{Action: guardcheck.Allow}, nil
	case "GUARDRAIL_INTERVENED":
	default:
		return guardcheck.Verdict{}, guardcheck.FailAnswer
	}
	block := guardcheck.Verdict{Action: guardcheck.Block}
	actions := guardcheck.Strings(reply.Assessments, "action")
	if slices.Contains(actions, "BLOCKED") || !slices.Contains(actions, "ANONYMIZED") || len(reply.Outputs) != n {
		return block, nil
	}
	texts := make([]string, n)
	for i, o := range reply.Outputs {
		if o.Text == nil {
			return block, nil
		}
		texts[i] = *o.Text
	}
	return guardcheck.Verdict{Action: guardcheck.Replace, Texts: texts}, nil
}
