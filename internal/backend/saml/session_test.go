// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package saml_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	csaml "github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
	dsig "github.com/russellhaering/goxmldsig"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/backend/saml"
	omniauth "github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/user"
)

func TestUserInfo(t *testing.T) {
	// Assertion parse is sensitive to time, signature expects XML to have exactly the same bytes as it was sent by IDP.
	// So we fake time here and add all possible request ids.
	for _, tt := range []struct {
		file       string
		rootURL    string
		time       string
		shouldFail bool
	}{
		{
			file:    "google",
			rootURL: "https://77.108.97.212:8099/",
			time:    "2023-06-01T16:28:13.346Z",
		},
		{
			file:    "microsoft",
			rootURL: "https://localhost:8099/",
			time:    "2023-06-01T16:14:13.346Z",
		},
		{
			file:    "samlsp",
			rootURL: "https://localhost:8099/",
			time:    "2023-06-01T16:14:13.346Z",
		},
	} {
		t.Run(tt.file, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tt.time)
			require.NoError(t, err)

			rootURL, err := url.Parse(tt.rootURL)
			require.NoError(t, err)

			d, err := os.ReadFile("testdata/" + tt.file + "_metadata.xml")
			require.NoError(t, err)

			idpMetadata, err := samlsp.ParseMetadata(d)
			require.NoError(t, err)

			opts := samlsp.Options{
				URL:         *rootURL,
				IDPMetadata: idpMetadata,
				Clock:       dsig.NewFakeClockAt(now),
			}

			sp := samlsp.DefaultServiceProvider(opts)

			d, err = os.ReadFile("testdata/" + tt.file + "_acs.xml")
			require.NoError(t, err)

			assertion, err := sp.ParseXMLResponse(d, []string{
				"id-2837ca5976dd42731472c4d4da0c953603232b9f",
				"id-3809fc8de18772f24b29629342ea4b91d6a5cadc",
				"id-ebe26e0275903436e5a2c334d90f3e953985fd75",
			}, *rootURL)
			require.NoError(t, err)

			user, err := saml.LocateUserInfo(assertion, nil)

			if tt.shouldFail {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			require.NotEmpty(t, user.Identity)
			require.NotEmpty(t, user.Fullname)
		})
	}
}

func TestReadLabelsFromAssertion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	s := state.WrapCore(inmem.NewState())

	sp := saml.NewSessionProvider(s, nil, zaptest.NewLogger(t), map[string]string{
		"identity": saml.IdentityAttribute,
	}, "", nil, false)

	authConfig := auth.NewAuthConfig()
	authConfig.TypedSpec().Value.Saml = &specs.AuthConfigSpec_SAML{
		LabelRules: map[string]string{
			"custom": "groups",
		},
	}

	require.NoError(t, s.Create(ctx, authConfig))

	for _, tt := range []struct {
		expectedLabels map[string]string
		assertion      *csaml.Assertion
		name           string
	}{
		{
			name: "simple",
			expectedLabels: map[string]string{
				auth.SAMLLabelPrefix + "role/admin": "",
			},
			assertion: &csaml.Assertion{
				AttributeStatements: []csaml.AttributeStatement{
					{
						Attributes: []csaml.Attribute{
							{
								FriendlyName: "Role",
								Values: []csaml.AttributeValue{
									{
										Value: "admin",
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "multivalue",
			expectedLabels: map[string]string{
				auth.SAMLLabelPrefix + "role/admin":      "",
				auth.SAMLLabelPrefix + "role/superadmin": "",
			},
			assertion: &csaml.Assertion{
				AttributeStatements: []csaml.AttributeStatement{
					{
						Attributes: []csaml.Attribute{
							{
								FriendlyName: "Role",
								Values: []csaml.AttributeValue{
									{
										Value: "admin",
									},
									{
										Value: "superadmin",
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "with custom rules",
			expectedLabels: map[string]string{
				auth.SAMLLabelPrefix + "groups/admins":      "",
				auth.SAMLLabelPrefix + "groups/superadmins": "",
			},
			assertion: &csaml.Assertion{
				AttributeStatements: []csaml.AttributeStatement{
					{
						Attributes: []csaml.Attribute{
							{
								Name: "custom",
								Values: []csaml.AttributeValue{
									{
										Value: "admins",
									},
									{
										Value: "superadmins",
									},
								},
							},
						},
					},
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			labels, err := sp.ReadLabelsFromAssertion(ctx, tt.assertion)

			require.NoError(t, err)
			require.EqualValues(t, tt.expectedLabels, labels)
		})
	}
}

func TestRoleInIdentityLabelRules(t *testing.T) {
	logger := zaptest.NewLogger(t)

	operatorRoleToDeveloper := auth.NewIdentityLabelRule("assign-operator-to-developer")

	operatorRoleToDeveloper.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/developer"}
	operatorRoleToDeveloper.TypedSpec().Value.AssignRole = string(role.Operator)

	readerRoleToDeveloper := auth.NewIdentityLabelRule("assign-reader-to-developer")

	readerRoleToDeveloper.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/developer"}
	readerRoleToDeveloper.TypedSpec().Value.AssignRole = string(role.Reader)

	adminRoleToManager := auth.NewIdentityLabelRule("assign-admin-to-manager")

	adminRoleToManager.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/manager"}
	adminRoleToManager.TypedSpec().Value.AssignRole = string(role.Admin)

	invalidRoleToFoobar := auth.NewIdentityLabelRule("assign-invalid-role-to-foobar")

	invalidRoleToFoobar.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/foobar"}
	invalidRoleToFoobar.TypedSpec().Value.AssignRole = "invalid-role"

	// match the role in the rules with the highest access level

	matchedRole := saml.MatchIdentityLabelRule(
		[]*auth.IdentityLabelRule{operatorRoleToDeveloper, readerRoleToDeveloper, adminRoleToManager, invalidRoleToFoobar},
		map[string]string{
			"saml.omni.sidero.dev/role/developer": "",
		}, logger,
	)

	require.EqualValues(t, matchedRole.TypedSpec().Value.AssignRole, role.Operator)

	matchedRole = saml.MatchIdentityLabelRule([]*auth.IdentityLabelRule{operatorRoleToDeveloper, invalidRoleToFoobar, adminRoleToManager}, map[string]string{
		"saml.omni.sidero.dev/role/manager": "",
	}, logger)

	require.EqualValues(t, matchedRole.TypedSpec().Value.AssignRole, role.Admin)

	// if the role in the rule is invalid, log it and return None

	matchedRole = saml.MatchIdentityLabelRule([]*auth.IdentityLabelRule{invalidRoleToFoobar}, map[string]string{
		"saml.omni.sidero.dev/role/foobar": "",
	}, logger)

	require.Nil(t, matchedRole)
}

func TestRoleCompare(t *testing.T) {
	require.Equal(t, 0, role.Admin.Compare(role.Admin)) //nolint:gocritic

	require.Equal(t, 1, role.Admin.Compare(role.None))

	require.Equal(t, -1, role.Operator.Compare(role.Admin))
}

func TestMatchIdentityLabelRuleNone(t *testing.T) {
	logger := zaptest.NewLogger(t)

	noneRoleToInactive := auth.NewIdentityLabelRule("assign-none-to-inactive")
	noneRoleToInactive.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/omni-none"}
	noneRoleToInactive.TypedSpec().Value.AssignRole = string(role.None)
	noneRoleToInactive.TypedSpec().Value.UpdateOnEachLogin = true

	// None role rule should be returned (not nil)
	matchedRule := saml.MatchIdentityLabelRule(
		[]*auth.IdentityLabelRule{noneRoleToInactive},
		map[string]string{
			"saml.omni.sidero.dev/role/omni-none": "",
		}, logger,
	)

	require.NotNil(t, matchedRule)
	require.EqualValues(t, matchedRule.TypedSpec().Value.AssignRole, role.None)
	require.True(t, matchedRule.TypedSpec().Value.UpdateOnEachLogin)
}

func TestMatchIdentityLabelRuleNoneWithHigherRulePresent(t *testing.T) {
	logger := zaptest.NewLogger(t)

	noneRule := auth.NewIdentityLabelRule("assign-none")
	noneRule.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/omni-none"}
	noneRule.TypedSpec().Value.AssignRole = string(role.None)

	readerRule := auth.NewIdentityLabelRule("assign-reader")
	readerRule.TypedSpec().Value.MatchLabels = []string{"saml.omni.sidero.dev/role/omni-reader"}
	readerRule.TypedSpec().Value.AssignRole = string(role.Reader)

	// User with only None label → returns None rule
	matchedRule := saml.MatchIdentityLabelRule(
		[]*auth.IdentityLabelRule{noneRule, readerRule},
		map[string]string{
			"saml.omni.sidero.dev/role/omni-none": "",
		}, logger,
	)

	require.NotNil(t, matchedRule)
	require.EqualValues(t, matchedRule.TypedSpec().Value.AssignRole, role.None)

	// User with both labels → Reader wins (highest role)
	matchedRule = saml.MatchIdentityLabelRule(
		[]*auth.IdentityLabelRule{noneRule, readerRule},
		map[string]string{
			"saml.omni.sidero.dev/role/omni-none":   "",
			"saml.omni.sidero.dev/role/omni-reader": "",
		}, logger,
	)

	require.NotNil(t, matchedRule)
	require.EqualValues(t, matchedRule.TypedSpec().Value.AssignRole, role.Reader)
}

const (
	lockedOutEmail = "locked-out@example.com"
	colleagueEmail = "colleague@example.com"
	developerLabel = "saml.omni.sidero.dev/role/developer"
)

// setupEnsureUser builds a state with two Admin users and one label rule, so ensureUser takes the
// "users already exist" branch and resolves a rule instead of bootstrapping the first admin.
func setupEnsureUser(ctx context.Context, t *testing.T, assignRole role.Role, updateOnEachLogin bool) state.State {
	t.Helper()

	st := state.WrapCore(inmem.NewState())

	for _, email := range []string{lockedOutEmail, colleagueEmail} {
		require.NoError(t, user.Ensure(ctx, st, email, role.Admin, false))
	}

	rule := auth.NewIdentityLabelRule("assign-to-developer")
	rule.TypedSpec().Value.MatchLabels = []string{developerLabel}
	rule.TypedSpec().Value.AssignRole = string(assignRole)
	rule.TypedSpec().Value.UpdateOnEachLogin = updateOnEachLogin

	require.NoError(t, st.Create(ctx, rule))

	return st
}

func roleOf(ctx context.Context, t *testing.T, st state.State, email string) string {
	t.Helper()

	identity, err := safe.StateGetByID[*auth.Identity](ctx, st, email)
	require.NoError(t, err)

	usr, err := safe.StateGetByID[*auth.User](ctx, st, identity.TypedSpec().Value.UserId)
	require.NoError(t, err)

	return usr.TypedSpec().Value.Role
}

func TestEnsureUserRecoveryAdmin(t *testing.T) {
	t.Parallel()

	samlLabels := map[string]string{developerLabel: ""}

	for _, tt := range []struct {
		name              string
		recoveryAdmin     string
		assignRole        role.Role
		expectedRole      role.Role
		updateOnEachLogin bool
	}{
		{
			name:              "recovery admin is not demoted",
			recoveryAdmin:     lockedOutEmail,
			assignRole:        role.Reader,
			updateOnEachLogin: true,
			expectedRole:      role.Admin,
		},
		{
			name:              "recovery admin is not stripped of every role",
			recoveryAdmin:     lockedOutEmail,
			assignRole:        role.None,
			updateOnEachLogin: true,
			expectedRole:      role.Admin,
		},
		{
			name:              "recovery admin still matches a rule that assigns Admin",
			recoveryAdmin:     lockedOutEmail,
			assignRole:        role.Admin,
			updateOnEachLogin: true,
			expectedRole:      role.Admin,
		},
		{
			name:              "email is matched case-insensitively",
			recoveryAdmin:     "Locked-Out@Example.com",
			assignRole:        role.Reader,
			updateOnEachLogin: true,
			expectedRole:      role.Admin,
		},
		{
			name:              "everyone else is still demoted",
			assignRole:        role.Reader,
			updateOnEachLogin: true,
			expectedRole:      role.Reader,
		},
		{
			name:          "a rule without updateOnEachLogin changes nobody",
			recoveryAdmin: lockedOutEmail,
			assignRole:    role.Reader,
			expectedRole:  role.Admin,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			st := setupEnsureUser(ctx, t, tt.assignRole, tt.updateOnEachLogin)

			sp := saml.NewSessionProvider(st, nil, zaptest.NewLogger(t), nil, tt.recoveryAdmin, nil, false)

			require.NoError(t, sp.EnsureUser(ctx, lockedOutEmail, samlLabels))

			require.EqualValues(t, tt.expectedRole, roleOf(ctx, t, st, lockedOutEmail))

			// the guard only covers the configured email, everyone else keeps what they had
			require.EqualValues(t, role.Admin, roleOf(ctx, t, st, colleagueEmail))
		})
	}
}

// TestEnsureUserRecoveryAdminNotCreated checks that a recovery admin with no identity yet is registered
// with the role its label rule assigns. Elevation happens on the next restart, not here.
func TestEnsureUserRecoveryAdminNotCreated(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	st := setupEnsureUser(ctx, t, role.Reader, true)

	const newcomer = "newcomer@example.com"

	sp := saml.NewSessionProvider(st, nil, zaptest.NewLogger(t), nil, newcomer, nil, false)

	require.NoError(t, sp.EnsureUser(ctx, newcomer, map[string]string{developerLabel: ""}))

	require.EqualValues(t, role.Reader, roleOf(ctx, t, st, newcomer))
}

func TestCreateSessionQuerySource(t *testing.T) {
	t.Parallel()

	acsURL, err := url.Parse("https://omni.example.com/saml/acs")
	require.NoError(t, err)

	tracker := samlsp.CookieRequestTracker{
		ServiceProvider: &csaml.ServiceProvider{AcsURL: *acsURL},
		NamePrefix:      "saml_",
		Codec:           &saml.Encoder{},
		MaxAge:          time.Minute,
	}

	for _, tt := range []struct {
		expectedQuery      url.Values
		name               string
		identity           string
		tracked            bool
		clearsReauthCookie bool
	}{
		{
			name:     "unsolicited response ignores the ACS query",
			identity: "user@example.com",
			expectedQuery: url.Values{
				"identity": {"user@example.com"},
				"fullname": {""},
			},
		},
		{
			name:               "tracked request keeps the login query",
			identity:           "user@example.com",
			tracked:            true,
			clearsReauthCookie: true,
			expectedQuery: url.Values{
				"identity": {"user@example.com"},
				"fullname": {""},
				"flow":     {"frontend"},
				"redirect": {"/tracked"},
			},
		},
		{
			name:    "failed login after a tracked request keeps the reauth cookie",
			tracked: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			t.Cleanup(cancel)

			st := state.WrapCore(inmem.NewState())

			authConfig := auth.NewAuthConfig()
			authConfig.TypedSpec().Value.Saml = &specs.AuthConfigSpec_SAML{}

			require.NoError(t, st.Create(ctx, authConfig))

			sp := saml.NewSessionProvider(st, tracker, zaptest.NewLogger(t), nil, "", nil, false)

			form := url.Values{}

			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/saml/acs?flow=frontend&redirect=/injected", nil)
			req.AddCookie(&http.Cookie{Name: omniauth.ReauthCookieName, Value: "1"})

			if tt.tracked {
				loginRec := httptest.NewRecorder()
				loginReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "/login?flow=frontend&redirect=/tracked", nil)

				index, trackErr := tracker.TrackRequest(loginRec, loginReq, "request-id")
				require.NoError(t, trackErr)

				loginRes := loginRec.Result()
				require.NoError(t, loginRes.Body.Close())

				for _, cookie := range loginRes.Cookies() {
					req.AddCookie(cookie)
				}

				form.Set("RelayState", index)
			}

			req.Form = form

			assertion := &csaml.Assertion{
				Subject: &csaml.Subject{NameID: &csaml.NameID{Value: "user@example.com"}},
				AttributeStatements: []csaml.AttributeStatement{
					{
						Attributes: []csaml.Attribute{
							{Name: "email", Values: []csaml.AttributeValue{{Value: tt.identity}}},
						},
					},
				},
			}

			rec := httptest.NewRecorder()

			if err := sp.CreateSession(rec, req, assertion); tt.identity == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			res := rec.Result()
			require.NoError(t, res.Body.Close())

			reauthCookieIndex := slices.IndexFunc(res.Cookies(), func(cookie *http.Cookie) bool {
				return cookie.Name == omniauth.ReauthCookieName
			})

			if !tt.clearsReauthCookie {
				require.Equal(t, -1, reauthCookieIndex, "expected the reauth cookie to be kept")
			} else {
				require.NotEqual(t, -1, reauthCookieIndex, "expected the reauth cookie to be cleared")
				require.Equal(t, -1, res.Cookies()[reauthCookieIndex].MaxAge)
			}

			if tt.identity == "" {
				return
			}

			location, err := url.Parse(rec.Header().Get("Location"))
			require.NoError(t, err)

			require.Equal(t, "/authenticate", location.Path)

			query := location.Query()
			require.NotEmpty(t, query.Get("session"))
			query.Del("session")

			require.Equal(t, tt.expectedQuery, query)
		})
	}
}

func TestCreateSessionStoresReadableAssertion(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	st := state.WrapCore(inmem.NewState())

	authConfig := auth.NewAuthConfig()
	authConfig.TypedSpec().Value.Saml = &specs.AuthConfigSpec_SAML{}

	require.NoError(t, st.Create(ctx, authConfig))

	sp := saml.NewSessionProvider(st, samlsp.CookieRequestTracker{}, zaptest.NewLogger(t), nil, "", nil, false)

	signature := etree.NewElement("ds:Signature")
	signature.CreateElement("ds:SignedInfo")

	assertion := &csaml.Assertion{
		IssueInstant: time.Now(),
		Signature:    signature,
		Subject:      &csaml.Subject{NameID: &csaml.NameID{Value: "user@example.com"}},
		AttributeStatements: []csaml.AttributeStatement{
			{
				Attributes: []csaml.Attribute{
					{Name: "email", Values: []csaml.AttributeValue{{Value: "user@example.com"}}},
				},
			},
		},
	}

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/saml/acs", nil)
	req.Form = url.Values{}

	rec := httptest.NewRecorder()

	require.NoError(t, sp.CreateSession(rec, req, assertion))

	location, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)

	stored, err := safe.StateGetByID[*auth.SAMLAssertion](ctx, st, location.Query().Get("session"))
	require.NoError(t, err)

	var storedAssertion csaml.Assertion

	require.NoError(t, json.Unmarshal(stored.TypedSpec().Value.Data, &storedAssertion))
	require.True(t, assertion.IssueInstant.Equal(storedAssertion.IssueInstant))
}

func TestCreateSessionLogsStaleLogin(t *testing.T) {
	t.Parallel()

	acsURL, err := url.Parse("https://omni.example.com/saml/acs")
	require.NoError(t, err)

	tracker := samlsp.CookieRequestTracker{
		ServiceProvider: &csaml.ServiceProvider{AcsURL: *acsURL},
		NamePrefix:      "saml_",
		Codec:           &saml.Encoder{},
		MaxAge:          time.Minute,
	}

	now := time.Now()

	for _, tt := range []struct {
		authnInstant            time.Time
		name                    string
		expectedWarning         string
		inResponseTo            string
		relayState              bool
		requireReauthForNewKeys bool
	}{
		{
			name:                    "required, fresh login",
			authnInstant:            now.Add(-time.Minute),
			inResponseTo:            "request-id",
			requireReauthForNewKeys: true,
		},
		{
			name:                    "required, old login",
			authnInstant:            now.Add(-time.Hour),
			inResponseTo:            "request-id",
			requireReauthForNewKeys: true,
			expectedWarning:         "could not confirm a fresh login at the identity provider",
		},
		{
			name:                    "required, old login with RelayState",
			authnInstant:            now.Add(-time.Hour),
			inResponseTo:            "request-id",
			relayState:              true,
			requireReauthForNewKeys: true,
			expectedWarning:         "could not confirm a fresh login at the identity provider",
		},
		{
			name:                    "required, login in the future",
			authnInstant:            now.Add(time.Hour),
			inResponseTo:            "request-id",
			requireReauthForNewKeys: true,
			expectedWarning:         "could not confirm a fresh login at the identity provider",
		},
		{
			name:                    "required, no authentication instant",
			inResponseTo:            "request-id",
			requireReauthForNewKeys: true,
			expectedWarning:         "SAML assertion has no authentication instant, cannot check that the login is fresh",
		},
		{
			name:                    "required, IdP-initiated response with an old login",
			authnInstant:            now.Add(-time.Hour),
			requireReauthForNewKeys: true,
		},
		{
			name:                    "required, response to an untracked request with an old login",
			authnInstant:            now.Add(-time.Hour),
			inResponseTo:            "untracked-request-id",
			requireReauthForNewKeys: true,
		},
		{
			name:         "not required, old login",
			authnInstant: now.Add(-time.Hour),
			inResponseTo: "request-id",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			t.Cleanup(cancel)

			st := state.WrapCore(inmem.NewState())

			authConfig := auth.NewAuthConfig()
			authConfig.TypedSpec().Value.Saml = &specs.AuthConfigSpec_SAML{}

			require.NoError(t, st.Create(ctx, authConfig))

			core, logs := observer.New(zap.WarnLevel)

			sp := saml.NewSessionProvider(st, tracker, zap.New(core), nil, "", nil, tt.requireReauthForNewKeys)

			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/saml/acs", nil)
			req.Form = url.Values{}

			loginRec := httptest.NewRecorder()

			index, err := tracker.TrackRequest(loginRec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/login", nil), "request-id")
			require.NoError(t, err)

			if tt.relayState {
				req.Form.Set("RelayState", index)
			}

			loginRes := loginRec.Result()
			require.NoError(t, loginRes.Body.Close())

			for _, cookie := range loginRes.Cookies() {
				req.AddCookie(cookie)
			}

			subject := &csaml.Subject{NameID: &csaml.NameID{Value: "user@example.com"}}

			if tt.inResponseTo != "" {
				subject.SubjectConfirmations = []csaml.SubjectConfirmation{
					{SubjectConfirmationData: &csaml.SubjectConfirmationData{InResponseTo: tt.inResponseTo}},
				}
			}

			assertion := &csaml.Assertion{
				Subject: subject,
				AttributeStatements: []csaml.AttributeStatement{
					{
						Attributes: []csaml.Attribute{
							{Name: "email", Values: []csaml.AttributeValue{{Value: "user@example.com"}}},
						},
					},
				},
			}

			if !tt.authnInstant.IsZero() {
				assertion.AuthnStatements = []csaml.AuthnStatement{{AuthnInstant: tt.authnInstant}}
			}

			require.NoError(t, sp.CreateSession(httptest.NewRecorder(), req, assertion))

			if tt.expectedWarning == "" {
				require.Zero(t, logs.Len())

				return
			}

			require.Equal(t, 1, logs.FilterMessage(tt.expectedWarning).Len())
		})
	}
}
