package bedrock

import (
	"context"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/zapway/zapway/pkg/provider"
)

// TestConnection resolves the credentials of the configured auth mode and
// reports the AWS identity they act as, using STS GetCallerIdentity. That call
// needs no IAM permission and works for every mode. It makes no Bedrock call,
// because no model is known when a provider is saved. The result holds no
// secret: the access key id is masked and the secret key never appears.
func (a *Adapter) TestConnection(ctx context.Context) (provider.ConnectionResult, error) {
	cred, err := a.pick(ctx)
	if err != nil {
		return provider.ConnectionResult{}, err
	}
	c, p, err := a.res.retrieve(ctx, cred)
	if err != nil {
		a.report(cred.ID, err)
		return provider.ConnectionResult{}, err
	}
	client := sts.New(sts.Options{Region: a.settings.Region, Credentials: p}, a.res.stsOptions)
	out, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		cerr := classifyCredError(ctx, err)
		a.report(cred.ID, cerr)
		return provider.ConnectionResult{}, cerr
	}
	a.report(cred.ID, nil)

	d := map[string]string{
		"region":            a.settings.Region,
		"auth_mode":         a.res.mode,
		"credential_source": c.Source,
	}
	if out.Account != nil {
		d["account"] = *out.Account
	}
	if out.UserId != nil {
		d["user_id"] = *out.UserId
	}
	switch a.res.mode {
	case modeAssumeRole:
		d["role_arn"] = a.settings.RoleARN
	case modeAccessKey:
		d["access_key_id"] = maskKeyID(c.AccessKeyID)
	}
	res := provider.ConnectionResult{Details: d}
	if out.Arn != nil {
		res.Identity = *out.Arn
	}
	return res, nil
}

// maskKeyID keeps the first and last four characters of an access key id.
func maskKeyID(id string) string {
	if len(id) <= 8 {
		return strings.Repeat("*", len(id))
	}
	return id[:4] + "…" + id[len(id)-4:]
}
