// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package clusterserviceaccount

import "time"

// WatchCheckInterval exports watchCheckInterval for testing.
const WatchCheckInterval = watchCheckInterval

// WatcherBroken reports whether a watcher of the given age, with the given number of failures, has to be replaced.
func WatcherBroken(client ClusterClient, age time.Duration, synced bool, failures int32) bool {
	w := &watcher{client: client, startedAt: time.Now().Add(-age), failuresResetAt: time.Now()}
	w.synced.Store(synced)
	w.failures.Store(failures)

	return w.broken()
}
