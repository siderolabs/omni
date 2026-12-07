// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package audit_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/cosi-project/state-sqlite/pkg/sqlitexx"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/siderolabs/gen/xtesting/must"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/hooks"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/sqlite"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
)

//go:embed testdata/expected_events.jsonlog
var logData string

func TestAudit(t *testing.T) {
	config := config.LogsAudit{
		Enabled: new(true),
	}

	db := testDB(t)

	l := must.Value(audit.NewLog(t.Context(), config, db, zaptest.NewLogger(t)))(t)

	hooks.Init(l)

	res := auth.NewPublicKey("917e47635eb900d0ae66271dd1e06966e048c4f3")

	res.Metadata().Labels().Set(auth.LabelPublicKeyUserID, "002cf196-1767-43fd-8e3d-91241e2ce70c")

	res.TypedSpec().Value.Identity = &specs.Identity{Email: "dmitry.matrenichev@siderolabs.com"}
	res.TypedSpec().Value.PublicKey = nil
	res.TypedSpec().Value.Expiration = timestamppb.New(time.Unix(1325587579, 0))

	createCtx := func() context.Context {
		ad := auditlog.Data{
			Session: auditlog.Session{
				UserAgent: "Mozilla/5.0",
			},
		}

		return ctxstore.WithValue(t.Context(), &ad)
	}

	actions := []func(*testing.T){
		func(t *testing.T) {
			fn := l.LogCreate(res)

			require.NoError(t, fn(createCtx(), res))
		},
		func(t *testing.T) {
			newRes := res.DeepCopy().(*auth.PublicKey) //nolint:errcheck,forcetypeassert
			newRes.TypedSpec().Value.Confirmed = true  //nolint:staticcheck
			fn := l.LogUpdate(res)

			require.NoError(t, fn(createCtx(), res, newRes))

			res = newRes
		},
		func(t *testing.T) {
			newRes := res.DeepCopy().(*auth.PublicKey) //nolint:errcheck,forcetypeassert
			newRes.TypedSpec().Value.Confirmed = false //nolint:staticcheck
			fn := l.LogUpdateWithConflicts(res.Metadata())

			require.NoError(t, fn(createCtx(), res, newRes))

			res = newRes
		},
		func(t *testing.T) {
			fn := l.LogDestroy(res.Metadata())

			require.NoError(t, fn(createCtx(), res.Metadata()))
		},
		func(t *testing.T) {
			fn := l.LogCreate(res)

			require.NoError(t, fn(createCtx(), res))
		},
	}

	for _, action := range actions {
		action(t)
	}

	rdr, err := l.Reader(t.Context(), auditlog.ReadFilters{End: time.Now().Add(5 * time.Second)})
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, rdr.Close())
	})

	var sb strings.Builder

	for {
		data, err := rdr.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		require.NoError(t, err)

		sb.Write(data)
	}

	cmpIgnoreTime(t, logData, sb.String())
}

func TestPhaseChangeIsAudited(t *testing.T) {
	config := config.LogsAudit{
		Enabled: new(true),
	}

	db := testDB(t)

	l := must.Value(audit.NewLog(t.Context(), config, db, zaptest.NewLogger(t)))(t)

	hooks.Init(l)

	res := auth.NewPublicKey("phase-change-test")

	res.Metadata().Labels().Set(auth.LabelPublicKeyUserID, "002cf196-1767-43fd-8e3d-91241e2ce70c")

	res.TypedSpec().Value.Identity = &specs.Identity{Email: "test@siderolabs.com"}
	res.TypedSpec().Value.Expiration = timestamppb.New(time.Unix(1325587579, 0))

	createCtx := func() context.Context {
		ad := auditlog.Data{
			Session: auditlog.Session{
				UserAgent: "Mozilla/5.0",
			},
		}

		return ctxstore.WithValue(t.Context(), &ad)
	}

	// First, create the resource.
	fn := l.LogCreate(res)
	require.NoError(t, fn(createCtx(), res))

	// Now update with only the phase changed (same spec).
	newRes := res.DeepCopy().(*auth.PublicKey) //nolint:errcheck,forcetypeassert
	newRes.Metadata().SetPhase(resource.PhaseTearingDown)

	updateFn := l.LogUpdate(res)
	require.NoError(t, updateFn(createCtx(), res, newRes))

	// Read all events and verify we got a teardown event.
	rdr, err := l.Reader(t.Context(), auditlog.ReadFilters{End: time.Now().Add(5 * time.Second)})
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, rdr.Close())
	})

	var events []map[string]any

	for {
		data, err := rdr.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		require.NoError(t, err)

		var event map[string]any

		require.NoError(t, json.Unmarshal(data, &event))

		events = append(events, event)
	}

	require.Len(t, events, 2, "expected create + teardown events")
	require.Equal(t, "create", events[0]["event_type"])
	require.Equal(t, "teardown", events[1]["event_type"])
}

func TestMetadataChangeIsAudited(t *testing.T) {
	for _, tc := range []struct {
		modify    func(md *resource.Metadata)
		name      string
		expectLog bool
	}{
		{
			name:      "label",
			modify:    func(md *resource.Metadata) { md.Labels().Set("foo", "bar") },
			expectLog: true,
		},
		{
			name:      "annotation",
			modify:    func(md *resource.Metadata) { md.Annotations().Set("foo", "bar") },
			expectLog: true,
		},
		{
			name:      "finalizer",
			modify:    func(md *resource.Metadata) { md.Finalizers().Add("foo") },
			expectLog: true,
		},
		{
			name: "version and updated",
			modify: func(md *resource.Metadata) {
				md.SetVersion(md.Version().Next())
				md.SetUpdated(time.Now().Add(time.Hour))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := config.LogsAudit{
				Enabled: new(true),
			}

			l := must.Value(audit.NewLog(t.Context(), config, testDB(t), zaptest.NewLogger(t)))(t)

			hooks.Init(l)

			res := auth.NewPublicKey("metadata-change-test")

			res.Metadata().Labels().Set(auth.LabelPublicKeyUserID, "002cf196-1767-43fd-8e3d-91241e2ce70c")

			res.TypedSpec().Value.Identity = &specs.Identity{Email: "test@siderolabs.com"}
			res.TypedSpec().Value.Expiration = timestamppb.New(time.Unix(1325587579, 0))

			ctx := ctxstore.WithValue(t.Context(), &auditlog.Data{Session: auditlog.Session{UserAgent: "Mozilla/5.0"}})

			newRes := res.DeepCopy().(*auth.PublicKey) //nolint:errcheck,forcetypeassert
			tc.modify(newRes.Metadata())

			require.NoError(t, l.LogUpdate(res)(ctx, res, newRes))

			rdr, err := l.Reader(t.Context(), auditlog.ReadFilters{End: time.Now().Add(5 * time.Second)})
			require.NoError(t, err)

			t.Cleanup(func() {
				require.NoError(t, rdr.Close())
			})

			var events int

			for {
				_, err := rdr.Read()
				if errors.Is(err, io.EOF) {
					break
				}

				require.NoError(t, err)

				events++
			}

			if tc.expectLog {
				require.Equal(t, 1, events)
			} else {
				require.Zero(t, events)
			}
		})
	}
}

// TestAuditStateTeardown verifies the auditState wrapper emits a "teardown"
// event when state.Teardown is called for a type with an update hook.
func TestAuditStateTeardown(t *testing.T) {
	st, l := newAuditStateWithHooks(t)

	res := newPublicKey(t, "teardown-key")
	require.NoError(t, st.Create(t.Context(), res))

	_, err := st.Teardown(t.Context(), res.Metadata())
	require.NoError(t, err)

	events := readAuditEvents(t, l)
	require.Len(t, events, 2, "expected create + teardown events")
	require.Equal(t, "create", events[0]["event_type"])
	require.Equal(t, "teardown", events[1]["event_type"])
}

// TestAuditStateTeardownAndDestroy verifies the auditState wrapper emits both
// a "teardown" and a "destroy" event when state.TeardownAndDestroy is called.
func TestAuditStateTeardownAndDestroy(t *testing.T) {
	st, l := newAuditStateWithHooks(t)

	res := newPublicKey(t, "teardown-and-destroy-key")
	require.NoError(t, st.Create(t.Context(), res))

	require.NoError(t, st.TeardownAndDestroy(t.Context(), res.Metadata()))

	events := readAuditEvents(t, l)
	require.Len(t, events, 3, "expected create + teardown + destroy events")
	require.Equal(t, "create", events[0]["event_type"])
	require.Equal(t, "teardown", events[1]["event_type"])
	require.Equal(t, "destroy", events[2]["event_type"])
}

// TestAuditStateTeardownNoHook verifies that types without registered hooks
// produce no audit events on Teardown / TeardownAndDestroy.
func TestAuditStateTeardownNoHook(t *testing.T) {
	config := config.LogsAudit{Enabled: new(true)}
	l := must.Value(audit.NewLog(t.Context(), config, testDB(t), zaptest.NewLogger(t)))(t)
	// no hooks registered

	st := audit.WrapState(state.WrapCore(inmem.NewState()), l)

	res := newPublicKey(t, "no-hook-key")
	require.NoError(t, st.Create(t.Context(), res))

	_, err := st.Teardown(t.Context(), res.Metadata())
	require.NoError(t, err)

	require.NoError(t, st.TeardownAndDestroy(t.Context(), res.Metadata()))

	require.Empty(t, readAuditEvents(t, l))
}

func newAuditStateWithHooks(t *testing.T) (state.State, *audit.Log) {
	t.Helper()

	config := config.LogsAudit{Enabled: new(true)}
	l := must.Value(audit.NewLog(t.Context(), config, testDB(t), zaptest.NewLogger(t)))(t)

	hooks.Init(l)

	return audit.WrapState(state.WrapCore(inmem.NewState()), l), l
}

func newPublicKey(t *testing.T, id string) *auth.PublicKey {
	t.Helper()

	res := auth.NewPublicKey(id)

	res.Metadata().Labels().Set(auth.LabelPublicKeyUserID, "002cf196-1767-43fd-8e3d-91241e2ce70c")
	res.TypedSpec().Value.Identity = &specs.Identity{Email: "test@siderolabs.com"}
	res.TypedSpec().Value.Expiration = timestamppb.New(time.Unix(1325587579, 0))

	return res
}

func TestK8SAccessAuditFilter(t *testing.T) {
	testCases := []struct {
		name        string
		method      string
		target      string
		expectAudit bool
	}{
		{
			name:   "get",
			method: http.MethodGet,
			target: "/api/v1/namespaces/default/pods",
		},
		{
			name:   "head",
			method: http.MethodHead,
			target: "/api/v1/namespaces/default/pods",
		},
		{
			name:   "options",
			method: http.MethodOptions,
			target: "/api/v1/namespaces/default/pods",
		},
		{
			name:   "server side dry run patch",
			method: http.MethodPatch,
			target: "/apis/apps/v1/namespaces/default/deployments/guestbook-ui?dryRun=All&fieldManager=argocd-controller",
		},
		{
			name:   "server side dry run delete",
			method: http.MethodDelete,
			target: "/api/v1/namespaces/default/configmaps/test?dryRun=All",
		},
		{
			name:        "invalid bare dry run remains audited",
			method:      http.MethodPatch,
			target:      "/apis/apps/v1/namespaces/default/deployments/guestbook-ui?dryRun",
			expectAudit: true,
		},
		{
			name:        "invalid false dry run remains audited",
			method:      http.MethodPatch,
			target:      "/apis/apps/v1/namespaces/default/deployments/guestbook-ui?dryRun=false",
			expectAudit: true,
		},
		{
			name:   "self subject access review",
			method: http.MethodPost,
			target: "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews",
		},
		{
			name:        "subject access review remains audited",
			method:      http.MethodPost,
			target:      "/apis/authorization.k8s.io/v1/subjectaccessreviews",
			expectAudit: true,
		},
		{
			name:        "create remains audited",
			method:      http.MethodPost,
			target:      "/api/v1/namespaces",
			expectAudit: true,
		},
		{
			name:        "patch remains audited",
			method:      http.MethodPatch,
			target:      "/apis/apps/v1/namespaces/default/deployments/guestbook-ui",
			expectAudit: true,
		},
		{
			name:        "websocket exec",
			method:      http.MethodGet,
			target:      "/api/v1/namespaces/default/pods/nginx/exec?command=sh&stdin=true&stdout=true&tty=true",
			expectAudit: true,
		},
		{
			name:        "websocket attach",
			method:      http.MethodGet,
			target:      "/api/v1/namespaces/default/pods/nginx/attach?stdin=true&stdout=true",
			expectAudit: true,
		},
		{
			name:        "websocket port-forward",
			method:      http.MethodGet,
			target:      "/api/v1/namespaces/default/pods/nginx/portforward?ports=8080",
			expectAudit: true,
		},
		{
			name:        "spdy exec",
			method:      http.MethodPost,
			target:      "/api/v1/namespaces/default/pods/nginx/exec?command=ls",
			expectAudit: true,
		},
		{
			name:   "websocket exec dry run",
			method: http.MethodGet,
			target: "/api/v1/namespaces/default/pods/nginx/exec?command=ls&dryRun=All",
		},
		{
			name:   "pod logs",
			method: http.MethodGet,
			target: "/api/v1/namespaces/default/pods/nginx/log",
		},
		{
			name:   "pod proxy",
			method: http.MethodGet,
			target: "/api/v1/namespaces/default/pods/nginx/proxy/",
		},
		{
			name:   "get pod named exec",
			method: http.MethodGet,
			target: "/api/v1/namespaces/default/pods/exec",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			config := config.LogsAudit{
				Enabled: new(true),
			}

			l := must.Value(audit.NewLog(t.Context(), config, testDB(t), zaptest.NewLogger(t)))(t)
			handler := l.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))

			ctx := ctxstore.WithValue(t.Context(), &auditlog.Data{
				K8SAccess: &auditlog.K8SAccess{
					FullMethodName: tc.method + " " + strings.Split(tc.target, "?")[0],
					ClusterName:    "cluster1",
				},
				Session: auditlog.Session{
					Email: "user@example.com",
				},
			})
			req := httptest.NewRequestWithContext(ctx, tc.method, tc.target, nil)

			handler.ServeHTTP(httptest.NewRecorder(), req)

			events := readAuditEvents(t, l)
			if !tc.expectAudit {
				require.Empty(t, events)

				return
			}

			require.Len(t, events, 1)
			require.Equal(t, "k8s_access", events[0]["event_type"])
		})
	}
}

// TestTalosAccessRecordsTheOutcome checks that a refused Talos access is recorded, carrying the outcome, and that an
// allowed one is recorded without it.
func TestTalosAccessRecordsTheOutcome(t *testing.T) {
	for _, test := range []struct {
		name   string
		denied bool
	}{
		{name: "allowed"},
		{name: "refused", denied: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			l := must.Value(audit.NewLog(t.Context(), config.LogsAudit{Enabled: new(true)}, testDB(t), zaptest.NewLogger(t)))(t)

			ctx := ctxstore.WithValue(t.Context(), &auditlog.Data{
				Session: auditlog.Session{UserAgent: "Mozilla/5.0", Email: "user@example.com"},
			})

			require.NoError(t, l.AuditTalosAccess(ctx, auditlog.TalosAccess{
				FullMethodName: "machine.MachineService/Hostname",
				ClusterName:    "cluster1",
				MachineIP:      "node1",
				Denied:         test.denied,
			}))

			events := readAuditEvents(t, l)
			require.Len(t, events, 1)

			eventData, ok := events[0]["event_data"].(map[string]any)
			require.True(t, ok)

			talosAccess, ok := eventData["talos_access"].(map[string]any)
			require.True(t, ok)

			assert.Equal(t, "talos_access", events[0]["event_type"])
			assert.Equal(t, "machine.MachineService/Hostname", talosAccess["full_method_name"])
			assert.Equal(t, "cluster1", talosAccess["cluster_name"])

			if test.denied {
				assert.Equal(t, true, talosAccess["denied"])
			} else {
				assert.NotContains(t, talosAccess, "denied")
			}
		})
	}
}

// TestKubeconfigIssuanceIsAudited checks that an issued kubeconfig is recorded with its own event type and cluster.
func TestKubeconfigIssuanceIsAudited(t *testing.T) {
	l := must.Value(audit.NewLog(t.Context(), config.LogsAudit{Enabled: new(true)}, testDB(t), zaptest.NewLogger(t)))(t)

	ctx := ctxstore.WithValue(t.Context(), &auditlog.Data{
		Session: auditlog.Session{UserAgent: "Mozilla/5.0", Email: "user@example.com"},
	})

	require.NoError(t, l.AuditKubeconfigIssuance(ctx, auditlog.KubeconfigIssuance{
		ClusterName:          "cluster1",
		Type:                 auditlog.KubeconfigTypeServiceAccount,
		ServiceAccountUser:   "sa",
		ServiceAccountGroups: []string{"system:masters"},
	}))

	events := readAuditEvents(t, l)
	require.Len(t, events, 1)

	eventData, ok := events[0]["event_data"].(map[string]any)
	require.True(t, ok)

	kubeconfigIssuance, ok := eventData["kubeconfig_issuance"].(map[string]any)
	require.True(t, ok)

	assert.Equal(t, "kubeconfig_issuance", events[0]["event_type"])
	assert.Equal(t, "cluster1", kubeconfigIssuance["cluster_name"])
	assert.Equal(t, "service_account", kubeconfigIssuance["type"])
	assert.Equal(t, "sa", kubeconfigIssuance["service_account_user"])
	assert.Equal(t, []any{"system:masters"}, kubeconfigIssuance["service_account_groups"])
	assert.NotContains(t, kubeconfigIssuance, "denied")
}

// TestDeniedConfigIssuanceIsAudited checks that refused kubeconfig and talosconfig requests are recorded with the outcome.
func TestDeniedConfigIssuanceIsAudited(t *testing.T) {
	l := must.Value(audit.NewLog(t.Context(), config.LogsAudit{Enabled: new(true)}, testDB(t), zaptest.NewLogger(t)))(t)

	newCtx := func() context.Context {
		return ctxstore.WithValue(t.Context(), &auditlog.Data{
			Session: auditlog.Session{UserAgent: "Mozilla/5.0", Email: "user@example.com"},
		})
	}

	require.NoError(t, l.AuditKubeconfigIssuance(newCtx(), auditlog.KubeconfigIssuance{
		ClusterName: "cluster1",
		Type:        auditlog.KubeconfigTypeBreakGlass,
		Denied:      true,
	}))

	require.NoError(t, l.AuditTalosconfigIssuance(newCtx(), auditlog.TalosconfigIssuance{
		ClusterName: "cluster1",
		Type:        auditlog.TalosconfigTypeBreakGlass,
		Denied:      true,
	}))

	events := readAuditEvents(t, l)
	require.Len(t, events, 2)

	for i, key := range []string{"kubeconfig_issuance", "talosconfig_issuance"} {
		eventData, ok := events[i]["event_data"].(map[string]any)
		require.True(t, ok)

		issuance, ok := eventData[key].(map[string]any)
		require.True(t, ok)

		assert.Equal(t, key, events[i]["event_type"])
		assert.Equal(t, "cluster1", issuance["cluster_name"])
		assert.Equal(t, true, issuance["denied"])
	}
}

// TestTalosconfigIssuanceIsAudited checks that an issued talosconfig is recorded with its own event type and cluster.
func TestTalosconfigIssuanceIsAudited(t *testing.T) {
	l := must.Value(audit.NewLog(t.Context(), config.LogsAudit{Enabled: new(true)}, testDB(t), zaptest.NewLogger(t)))(t)

	ctx := ctxstore.WithValue(t.Context(), &auditlog.Data{
		Session: auditlog.Session{UserAgent: "Mozilla/5.0", Email: "user@example.com"},
	})

	require.NoError(t, l.AuditTalosconfigIssuance(ctx, auditlog.TalosconfigIssuance{
		ClusterName: "cluster1",
		Type:        auditlog.TalosconfigTypeBreakGlass,
	}))

	events := readAuditEvents(t, l)
	require.Len(t, events, 1)

	eventData, ok := events[0]["event_data"].(map[string]any)
	require.True(t, ok)

	talosconfigIssuance, ok := eventData["talosconfig_issuance"].(map[string]any)
	require.True(t, ok)

	assert.Equal(t, "talosconfig_issuance", events[0]["event_type"])
	assert.Equal(t, "cluster1", talosconfigIssuance["cluster_name"])
	assert.Equal(t, "break_glass", talosconfigIssuance["type"])
}

// TestOIDCAuthenticationIsAudited checks that an OIDC login is recorded with the session of the user who approved it, and
// that it is found by its cluster and by its event type.
func TestOIDCAuthenticationIsAudited(t *testing.T) {
	for _, test := range []struct {
		name   string
		denied bool
	}{
		{name: "approved"},
		{name: "refused", denied: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			l := must.Value(audit.NewLog(t.Context(), config.LogsAudit{Enabled: new(true)}, testDB(t), zaptest.NewLogger(t)))(t)

			ctx := ctxstore.WithValue(t.Context(), &auditlog.Data{
				Session: auditlog.Session{UserAgent: "Mozilla/5.0", Email: "user@example.com"},
			})

			require.NoError(t, l.AuditOIDCAuthentication(ctx, auditlog.OIDCAuthentication{
				ClusterName: "cluster1",
				Flow:        auditlog.OIDCFlowKeyCode,
				Denied:      test.denied,
			}))

			// an entry of another cluster and type, which the filters leave out
			require.NoError(t, l.AuditTalosAccess(ctx, auditlog.TalosAccess{ClusterName: "cluster2"}))

			rdr, err := l.Reader(t.Context(), auditlog.ReadFilters{
				End:       time.Now().Add(5 * time.Second),
				ClusterID: "cluster1",
				EventType: auditlog.EventTypeOIDCAuthentication,
			})
			require.NoError(t, err)

			t.Cleanup(func() { require.NoError(t, rdr.Close()) })

			line, err := rdr.Read()
			require.NoError(t, err)

			var event map[string]any

			require.NoError(t, json.Unmarshal(line, &event))
			require.Equal(t, "oidc_authentication", event["event_type"])

			_, err = rdr.Read()
			require.ErrorIs(t, err, io.EOF)

			eventData, ok := event["event_data"].(map[string]any)
			require.True(t, ok)

			session, ok := eventData["session"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, "user@example.com", session["email"])

			authentication, ok := eventData["oidc_authentication"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, "cluster1", authentication["cluster_name"])
			require.Equal(t, "key_code", authentication["flow"])

			if test.denied {
				require.Equal(t, true, authentication["denied"])
			} else {
				require.NotContains(t, authentication, "denied")
			}
		})
	}
}

func TestAuditLogAccessIsAudited(t *testing.T) {
	config := config.LogsAudit{
		Enabled: new(true),
	}

	l := must.Value(audit.NewLog(t.Context(), config, testDB(t), zaptest.NewLogger(t)))(t)

	ctx := ctxstore.WithValue(t.Context(), &auditlog.Data{
		Session: auditlog.Session{
			UserAgent: "Mozilla/5.0",
			Email:     "user@example.com",
		},
	})

	filters := auditlog.ReadFilters{
		Start:     time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		End:       time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC),
		Search:    "some-search",
		ClusterID: "cluster1",
		EventType: auditlog.EventTypeTalosAccess,
	}

	require.NoError(t, l.AuditAuditLogAccess(ctx, filters))

	events := readAuditEvents(t, l)
	require.Len(t, events, 1)
	require.Equal(t, "audit_log_access", events[0]["event_type"])

	eventData, ok := events[0]["event_data"].(map[string]any)
	require.True(t, ok)

	session, ok := eventData["session"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "user@example.com", session["email"])

	access, ok := eventData["audit_log_access"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "2026-01-01T00:00:00Z", access["start"])
	require.Equal(t, "2026-01-31T00:00:00Z", access["end"])
	require.Equal(t, "some-search", access["search"])
	require.Equal(t, "cluster1", access["cluster_id"])
	require.Equal(t, "talos_access", access["event_type"])

	// a cluster-scoped access event is discoverable via the cluster ID filter
	rdr, err := l.Reader(t.Context(), auditlog.ReadFilters{End: time.Now().Add(5 * time.Second), ClusterID: "cluster1"})
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, rdr.Close())
	})

	_, err = rdr.Read()
	require.NoError(t, err)

	_, err = rdr.Read()
	require.ErrorIs(t, err, io.EOF)
}

func readAuditEvents(t *testing.T, l *audit.Log) []map[string]any {
	t.Helper()

	rdr, err := l.Reader(t.Context(), auditlog.ReadFilters{End: time.Now().Add(5 * time.Second)})
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, rdr.Close())
	})

	var events []map[string]any

	for {
		data, err := rdr.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		require.NoError(t, err)

		var event map[string]any

		require.NoError(t, json.Unmarshal(data, &event))

		events = append(events, event)
	}

	return events
}

func cmpIgnoreTime(t *testing.T, expected string, actual string) {
	expectedEvents := loadEvents(t, expected)
	actualEvents := loadEvents(t, actual)

	diff := cmp.Diff(expectedEvents, actualEvents, cmpopts.IgnoreMapEntries(func(k string, v any) bool {
		_, ok := v.(json.Number)

		return ok && k == "event_ts"
	}))
	if diff != "" {
		t.Fatalf("events mismatch (-want +got):\n%s", diff)
	}
}

func loadEvents(t *testing.T, events string) []any {
	var result []any

	decoder := json.NewDecoder(strings.NewReader(events))
	decoder.UseNumber()

	for {
		var event any

		err := decoder.Decode(&event)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			t.Fatalf("failed to decode event: %v", err)
		}

		result = append(result, event)
	}

	return result
}

func testDB(t *testing.T) *sqlitexx.Pool {
	t.Helper()

	conf := config.Default().Storage.Sqlite
	conf.SetPath(filepath.Join(t.TempDir(), "test.db"))

	db, err := sqlite.OpenDB(conf)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, db.Close())
	})

	return db
}
