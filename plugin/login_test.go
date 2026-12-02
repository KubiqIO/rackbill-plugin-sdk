package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type loginTestProvider struct {
	info     LoginProviderInfo
	begin    BeginLoginInput
	callback CompleteLoginInput
	authURL  string
	identity LoginIdentity
	err      error
}

func (p *loginTestProvider) Describe(context.Context) (LoginProviderInfo, error) {
	return p.info, p.err
}

func (p *loginTestProvider) BeginLogin(_ context.Context, in BeginLoginInput) (string, error) {
	p.begin = in
	return p.authURL, p.err
}

func (p *loginTestProvider) CompleteLogin(_ context.Context, in CompleteLoginInput) (LoginIdentity, error) {
	p.callback = in
	return p.identity, p.err
}

func TestLoginProviderAuthorizationCodeFlow(t *testing.T) {
	p := &loginTestProvider{
		info: LoginProviderInfo{
			Name: "directory", DisplayName: "Company directory", Version: "2.3", Maturity: MaturityStable,
			IconSVG: "<svg><circle r='4'/></svg>", ConfigFields: []ConfigField{
				{Key: "client_id", Label: "Application ID", Type: "text", Required: true},
				{Key: "client_secret", Label: "Application secret", Type: "secret", Required: true},
			},
		},
		authURL: "https://id.example.test/authorize?state=attempt-3&code_challenge=challenge-4",
	}
	client := pluginTestClient[LoginProvider](t, &LoginPlugin{Impl: p}, &LoginPlugin{})
	ctx := t.Context()
	if info, err := client.Describe(ctx); err != nil || !reflect.DeepEqual(info, p.info) {
		t.Fatalf("login provider = %+v, err %v", info, err)
	}

	begin := BeginLoginInput{
		TenantID: "tenant-8", RedirectURI: "https://billing.example.test/login/callback",
		State: "attempt-3", CodeChallenge: "challenge-4", Config: map[string]string{"client_id": "directory-app", "client_secret": "test-secret"},
	}
	if url, err := client.BeginLogin(ctx, begin); err != nil || url != p.authURL || !reflect.DeepEqual(p.begin, begin) {
		t.Fatalf("BeginLogin received %+v and returned %q, err %v", p.begin, url, err)
	}
	callback := CompleteLoginInput{
		TenantID: begin.TenantID, RedirectURI: begin.RedirectURI, Config: begin.Config,
		Code: "callback-code", CodeVerifier: "verifier-4",
	}
	identity := LoginIdentity{
		Status: LoginSucceeded, ProviderUserID: "subject-56", Email: "sam@example.test",
		DisplayName: "Sam Li", AvatarURL: "https://id.example.test/avatars/56",
	}
	for _, verified := range []bool{true, false} {
		identity.EmailVerified = verified
		p.identity = identity
		got, err := client.CompleteLogin(ctx, callback)
		if err != nil || got != identity || !reflect.DeepEqual(p.callback, callback) {
			t.Fatalf("CompleteLogin (verified=%t) received %+v and returned %+v, err %v", verified, p.callback, got, err)
		}
	}
	p.identity = LoginIdentity{Status: LoginFailed, FailureReason: "Authorization code expired."}
	if got, err := client.CompleteLogin(ctx, callback); err != nil || got != p.identity {
		t.Fatalf("declined code exchange returned %+v, err %v", got, err)
	}

	p.err = status.Error(codes.Unavailable, "identity provider unavailable")
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, LoginProviderInfo{}) {
		t.Fatalf("unavailable provider returned %+v, err %v", info, err)
	}
	if url, err := client.BeginLogin(ctx, begin); status.Code(err) != codes.Unavailable || url != "" {
		t.Fatalf("unavailable authorization returned %q, err %v", url, err)
	}
	if got, err := client.CompleteLogin(ctx, callback); status.Code(err) != codes.Unavailable || got != (LoginIdentity{}) {
		t.Fatalf("unavailable code exchange returned %+v, err %v", got, err)
	}
}
