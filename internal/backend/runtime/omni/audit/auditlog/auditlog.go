// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package auditlog provides an interface for writing audit logs and getting readers to read them.
package auditlog

import (
	"errors"
	"io"
	"net/netip"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
)

// ParseClientAddress parses a client address, unmapping IPv4-mapped IPv6 addresses, so that a client is always
// recorded and matched by the same address string.
func ParseClientAddress(s string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, err
	}

	return addr.Unmap(), nil
}

type Reader interface {
	io.Closer
	Read() ([]byte, error)
}

// Entry is a single audit log event read for streaming: the marshaled, newline-terminated
// payload and the storage id.
type Entry struct {
	Payload []byte
	ID      int64
}

// ErrFollowPositionLost means the position a follower reads from points beyond every stored
// event. Cleanup cannot cause this, it always spares the newest event so ids keep increasing,
// but a database replaced underneath, e.g. restored from a backup, can.
var ErrFollowPositionLost = errors.New("the follow position no longer exists")

// EventType represents the type of audit log event.
type EventType int

const (
	EventTypeUnspecified         EventType = iota
	EventTypeCreate                        // "create"
	EventTypeUpdate                        // "update"
	EventTypeUpdateWithConflicts           // "update_with_conflicts"
	EventTypeDestroy                       // "destroy"
	EventTypeTeardown                      // "teardown"
	EventTypeTalosAccess                   // "talos_access"
	EventTypeK8SAccess                     // "k8s_access"
	EventTypeAuditLogAccess                // "audit_log_access"
	EventTypeKubeconfigIssuance            // "kubeconfig_issuance"
	EventTypeTalosconfigIssuance           // "talosconfig_issuance"
	EventTypeOIDCAuthentication            // "oidc_authentication"
)

// SQLString returns the string stored in the database for this event type.
func (e EventType) SQLString() string {
	switch e {
	case EventTypeUnspecified:
		return ""
	case EventTypeCreate:
		return "create"
	case EventTypeUpdate:
		return "update"
	case EventTypeUpdateWithConflicts:
		return "update_with_conflicts"
	case EventTypeDestroy:
		return "destroy"
	case EventTypeTeardown:
		return "teardown"
	case EventTypeTalosAccess:
		return "talos_access"
	case EventTypeK8SAccess:
		return "k8s_access"
	case EventTypeAuditLogAccess:
		return "audit_log_access"
	case EventTypeKubeconfigIssuance:
		return "kubeconfig_issuance"
	case EventTypeTalosconfigIssuance:
		return "talosconfig_issuance"
	case EventTypeOIDCAuthentication:
		return "oidc_authentication"
	}

	return ""
}

// OrderByField represents the audit log field to sort by.
type OrderByField int

const (
	OrderByFieldUnspecified OrderByField = iota
	OrderByFieldDate
	OrderByFieldEventType
	OrderByFieldResourceType
	OrderByFieldResourceID
	OrderByFieldClusterID
	OrderByFieldActor
	OrderByFieldClientIP
)

// OrderByDir represents the sort direction for audit log queries.
type OrderByDir int

const (
	OrderByDirUnspecified OrderByDir = iota
	OrderByDirASC
	OrderByDirDESC
)

// ReadFilters holds optional filters for reading audit log events.
type ReadFilters struct {
	Start        time.Time
	End          time.Time
	Search       string
	ResourceType string
	ResourceID   string
	ClusterID    string
	Actor        string
	ClientIP     string
	EventType    EventType
	OrderByField OrderByField
	OrderByDir   OrderByDir
}

type Event struct {
	Data         *Data         `json:"event_data,omitempty"`
	Type         string        `json:"event_type,omitempty"`
	ResourceType resource.Type `json:"resource_type,omitempty"`
	ResourceID   string        `json:"resource_id,omitempty"`
	TimeMillis   int64         `json:"event_ts,omitempty"`
}

func MakeEvent(eventType string, resType resource.Type, resID resource.ID, data *Data) Event {
	return Event{
		Type:         eventType,
		ResourceType: resType,
		ResourceID:   resID,
		TimeMillis:   time.Now().UnixMilli(),
		Data:         data,
	}
}
