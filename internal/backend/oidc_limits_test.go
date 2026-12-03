// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package backend_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/internal/backend"
	oidcauth "github.com/siderolabs/omni/internal/pkg/auth/oidc"
)

func TestWrapOIDCHandler(t *testing.T) {
	t.Parallel()

	t.Run("query limit", func(t *testing.T) {
		t.Parallel()

		h := backend.WrapOIDCHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/authorize?state="+strings.Repeat("a", (16<<10)+1), nil)
		req.RemoteAddr = "198.51.100.10:1234"
		backend.SetClientAddress(req)

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusRequestURITooLong, rec.Code)

		okReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/authorize?state=ok", nil)
		okReq.RemoteAddr = "198.51.100.10:1234"
		backend.SetClientAddress(okReq)

		okRec := httptest.NewRecorder()
		h.ServeHTTP(okRec, okReq)
		assert.Equal(t, http.StatusOK, okRec.Code)
	})

	t.Run("body limit", func(t *testing.T) {
		t.Parallel()

		h := backend.WrapOIDCHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			if err != nil {
				if maxErr, ok := errors.AsType[*http.MaxBytesError](err); ok && maxErr != nil {
					http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)

					return
				}

				http.Error(w, err.Error(), http.StatusBadRequest)

				return
			}

			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/authorize", strings.NewReader(strings.Repeat("x", (16<<10)+1)))
		req.RemoteAddr = "198.51.100.11:1234"
		backend.SetClientAddress(req)

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)

		okReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/authorize", strings.NewReader("state=ok"))
		okReq.RemoteAddr = "198.51.100.11:1234"
		backend.SetClientAddress(okReq)

		okRec := httptest.NewRecorder()
		h.ServeHTTP(okRec, okReq)
		assert.Equal(t, http.StatusOK, okRec.Code)
	})

	t.Run("authorize rate limit and ipv6 prefix", func(t *testing.T) {
		t.Parallel()

		h := backend.WrapOIDCHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		for i := range 100 {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/authorize", nil)
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("2001:db8:1:2::%x, 10.0.0.5", i+1))
			req.RemoteAddr = "127.0.0.1:1234"
			backend.SetClientAddress(req)

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, "request %d", i)
		}

		limitedReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/authorize", nil)
		limitedReq.Header.Set("X-Forwarded-For", "2001:db8:1:2::ffff")
		limitedReq.RemoteAddr = "127.0.0.1:1234"
		backend.SetClientAddress(limitedReq)

		limitedRec := httptest.NewRecorder()
		h.ServeHTTP(limitedRec, limitedReq)
		assert.Equal(t, http.StatusTooManyRequests, limitedRec.Code)

		// Discovery endpoints remain unaffected even after /authorize is rate limited.
		keysReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/keys", nil)
		keysReq.Header.Set("X-Forwarded-For", "2001:db8:1:2::ffff")
		keysReq.RemoteAddr = "127.0.0.1:1234"
		backend.SetClientAddress(keysReq)

		keysRec := httptest.NewRecorder()
		h.ServeHTTP(keysRec, keysReq)
		assert.Equal(t, http.StatusOK, keysRec.Code)
	})

	t.Run("consume limits", func(t *testing.T) {
		t.Parallel()

		h := backend.WrapOIDCConsumeHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				_, err := io.ReadAll(r.Body)
				if err != nil {
					if maxErr, ok := errors.AsType[*http.MaxBytesError](err); ok && maxErr != nil {
						http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)

						return
					}

					http.Error(w, err.Error(), http.StatusBadRequest)

					return
				}
			}

			w.WriteHeader(http.StatusOK)
		}))

		queryReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/oidc/consume?state="+strings.Repeat("a", (16<<10)+1), nil)
		queryReq.RemoteAddr = "198.51.100.19:1234"
		backend.SetClientAddress(queryReq)

		queryRec := httptest.NewRecorder()
		h.ServeHTTP(queryRec, queryReq)
		assert.Equal(t, http.StatusRequestURITooLong, queryRec.Code)

		bodyReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oidc/consume", strings.NewReader(strings.Repeat("x", (16<<10)+1)))
		bodyReq.RemoteAddr = "198.51.100.19:1234"
		backend.SetClientAddress(bodyReq)

		bodyRec := httptest.NewRecorder()
		h.ServeHTTP(bodyRec, bodyReq)
		assert.Equal(t, http.StatusRequestEntityTooLarge, bodyRec.Code)

		for i := range 100 {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/oidc/consume", nil)
			req.RemoteAddr = "198.51.100.20:1234"
			backend.SetClientAddress(req)

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, "request %d", i)
		}

		limitedReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/oidc/consume", nil)
		limitedReq.RemoteAddr = "198.51.100.20:1234"
		backend.SetClientAddress(limitedReq)

		limitedRec := httptest.NewRecorder()
		h.ServeHTTP(limitedRec, limitedReq)
		assert.Equal(t, http.StatusTooManyRequests, limitedRec.Code)
	})
}

func TestOIDCProviderHTTPClientJWKSCache(t *testing.T) {
	t.Parallel()

	t.Run("caches jwks across forged tokens and refreshes after ttl", func(t *testing.T) {
		t.Parallel()

		key1, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)

		key2, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)

		rogueKey, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)

		var (
			mu        sync.Mutex
			activeKey = &key1.PublicKey
			activeKID = "k1"
			keysHits  atomic.Int32
			srvURL    string
			mux       = http.NewServeMux()
			nowTime   = time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
			nowTimeMu sync.Mutex
		)

		mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 srvURL,
				"authorization_endpoint": srvURL + "/authorize",
				"token_endpoint":         srvURL + "/token",
				"jwks_uri":               srvURL + "/keys",
			}))
		})
		mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
			keysHits.Add(1)

			mu.Lock()
			pub := activeKey
			kid := activeKID
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"alg": "RS256",
					"use": "sig",
					"kid": kid,
					"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
				}},
			}))
		})

		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		srvURL = srv.URL

		nowFn := func() time.Time {
			nowTimeMu.Lock()
			defer nowTimeMu.Unlock()

			return nowTime
		}
		advanceTime := func(d time.Duration) {
			nowTimeMu.Lock()
			nowTime = nowTime.Add(d)
			nowTimeMu.Unlock()
		}

		client := backend.NewOIDCProviderHTTPClient(nowFn)
		providerCtx := coidc.ClientContext(t.Context(), client)

		provider, err := coidc.NewProvider(providerCtx, srv.URL)
		require.NoError(t, err)

		verifier, err := oidcauth.NewIDTokenVerifier(t.Context(), provider, "omni", false)
		require.NoError(t, err)

		signToken := func(key *rsa.PrivateKey, kid string) string {
			tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss":            srv.URL,
				"sub":            "user-1",
				"aud":            "omni",
				"iat":            time.Now().Unix(),
				"exp":            time.Now().Add(time.Hour).Unix(),
				"email":          "admin@example.com",
				"email_verified": true,
			})
			tok.Header["kid"] = kid

			signed, signErr := tok.SignedString(key)
			require.NoError(t, signErr)

			return signed
		}

		for i := range 20 {
			forged := signToken(rogueKey, fmt.Sprintf("forged-%d", i))
			_, verifyErr := verifier.Verify(t.Context(), forged)
			require.Error(t, verifyErr)
		}

		assert.Equal(t, int32(1), keysHits.Load())

		claims, err := verifier.Verify(t.Context(), signToken(key1, "k1"))
		require.NoError(t, err)
		assert.Equal(t, "admin@example.com", claims.VerifiedEmail)
		assert.Equal(t, int32(1), keysHits.Load())

		mu.Lock()
		activeKey = &key2.PublicKey
		activeKID = "k2"
		mu.Unlock()

		advanceTime(30 * time.Second)

		_, err = verifier.Verify(t.Context(), signToken(key2, "k2"))
		require.Error(t, err)
		assert.Equal(t, int32(1), keysHits.Load())

		advanceTime(31 * time.Second)

		claims, err = verifier.Verify(t.Context(), signToken(key2, "k2"))
		require.NoError(t, err)
		assert.Equal(t, "admin@example.com", claims.VerifiedEmail)
		assert.Equal(t, int32(2), keysHits.Load())
	})

	t.Run("does not cache non-200 responses", func(t *testing.T) {
		t.Parallel()

		var hits atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)

				return
			}

			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`)) //nolint:errcheck
		}))
		t.Cleanup(srv.Close)

		client := backend.NewOIDCProviderHTTPClient(nil)

		req1, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/keys", nil)
		require.NoError(t, err)

		resp1, err := client.Do(req1)
		require.NoError(t, err)
		assert.Equal(t, http.StatusInternalServerError, resp1.StatusCode)
		require.NoError(t, resp1.Body.Close())

		req2, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/keys", nil)
		require.NoError(t, err)

		resp2, err := client.Do(req2)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp2.StatusCode)
		require.NoError(t, resp2.Body.Close())

		assert.Equal(t, int32(2), hits.Load())
	})

	t.Run("rejects 200 and non-200 responses larger than 1 MiB", func(t *testing.T) {
		t.Parallel()

		for _, code := range []int{http.StatusOK, http.StatusInternalServerError} {
			t.Run(fmt.Sprintf("status_%d", code), func(t *testing.T) {
				t.Parallel()

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(code)
					_, _ = w.Write([]byte(strings.Repeat("x", (1<<20)+1))) //nolint:errcheck
				}))
				t.Cleanup(srv.Close)

				client := backend.NewOIDCProviderHTTPClient(nil)

				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/keys", nil)
				require.NoError(t, err)

				resp, err := client.Do(req) //nolint:bodyclose
				require.Error(t, err)
				assert.Nil(t, resp)
				assert.ErrorContains(t, err, "exceeds")
			})
		}
	})
}
