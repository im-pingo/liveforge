package config

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Quota scopes select which usage tenant concurrent limits compare against.
const (
	QuotaScopeLocal   = "local"
	QuotaScopeCluster = "cluster"
)

const (
	maxClusterPeerMembers     = 64
	maxClusterPeerEventBuffer = 4096
	minClusterPeerEventBytes  = 256
	maxClusterPeerEventBytes  = 64 << 10
)

var clusterNodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$`)

// ClusterPeerTarget is one validated peer address. Scheme is empty when the
// member was configured as a bare host:port; callers then follow the API
// listener's TLS mode.
type ClusterPeerTarget struct {
	Scheme string
	Host   string
}

// ParseClusterPeerMember validates a cluster.peers member. Members are
// host:port or http(s)://host:port without path, query, fragment, or
// credentials.
func ParseClusterPeerMember(raw string) (ClusterPeerTarget, error) {
	member := strings.TrimSpace(raw)
	if member == "" {
		return ClusterPeerTarget{}, fmt.Errorf("must not be empty")
	}
	if !strings.Contains(member, "://") {
		if strings.ContainsAny(member, "/?#@") {
			return ClusterPeerTarget{}, fmt.Errorf("must be host:port or http(s)://host:port")
		}
		if _, port, err := net.SplitHostPort(member); err != nil || port == "" {
			return ClusterPeerTarget{}, fmt.Errorf("must be host:port or http(s)://host:port")
		}
		return ClusterPeerTarget{Host: strings.ToLower(member)}, nil
	}
	u, err := url.Parse(member)
	if err != nil {
		return ClusterPeerTarget{}, fmt.Errorf("must be host:port or http(s)://host:port")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ClusterPeerTarget{}, fmt.Errorf("scheme must be http or https")
	}
	if u.User != nil {
		return ClusterPeerTarget{}, fmt.Errorf("must not contain credentials")
	}
	if u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return ClusterPeerTarget{}, fmt.Errorf("must be host:port or http(s)://host:port")
	}
	return ClusterPeerTarget{Scheme: u.Scheme, Host: strings.ToLower(u.Host)}, nil
}

// ValidateClusterPeersConfig checks cluster.peers. Peer exchange requires the
// cluster module (forward or origin enabled) and cluster.relay_token, which
// authenticates every peer request. Members must stay inside
// cluster.allowed_hosts when that list is set.
func ValidateClusterPeersConfig(cluster ClusterConfig) error {
	peers := cluster.Peers
	if !peers.Enabled {
		return nil
	}
	if !cluster.Forward.Enabled && !cluster.Origin.Enabled {
		return fmt.Errorf("cluster.peers requires cluster.forward or cluster.origin to be enabled")
	}
	if strings.TrimSpace(cluster.RelayToken) == "" {
		return fmt.Errorf("cluster.peers requires cluster.relay_token")
	}
	if peers.NodeID != "" && !clusterNodeIDPattern.MatchString(peers.NodeID) {
		return fmt.Errorf("cluster.peers.node_id must match [A-Za-z0-9][A-Za-z0-9_.:-]{0,63}")
	}
	if len(peers.Members) == 0 {
		return fmt.Errorf("cluster.peers.members must list at least one peer")
	}
	if len(peers.Members) > maxClusterPeerMembers {
		return fmt.Errorf("cluster.peers.members must list at most %d peers", maxClusterPeerMembers)
	}
	allowed := clusterAllowedHostSet(cluster.AllowedHosts)
	seen := make(map[string]struct{}, len(peers.Members))
	for i, member := range peers.Members {
		target, err := ParseClusterPeerMember(member)
		if err != nil {
			return fmt.Errorf("cluster.peers.members[%d] %w", i, err)
		}
		if _, dup := seen[target.Host]; dup {
			return fmt.Errorf("cluster.peers.members[%d] duplicates host %q", i, target.Host)
		}
		seen[target.Host] = struct{}{}
		if len(allowed) > 0 {
			if _, ok := allowed[target.Host]; !ok {
				return fmt.Errorf("cluster.peers.members[%d] host %q is outside cluster.allowed_hosts", i, target.Host)
			}
		}
	}
	if peers.SyncInterval < time.Second || peers.SyncInterval > time.Minute {
		return fmt.Errorf("cluster.peers.sync_interval must be between 1s and 1m")
	}
	if peers.Timeout < 100*time.Millisecond || peers.Timeout > peers.SyncInterval {
		return fmt.Errorf("cluster.peers.timeout must be between 100ms and sync_interval")
	}
	if peers.StaleAfter < peers.SyncInterval || peers.StaleAfter > 10*time.Minute {
		return fmt.Errorf("cluster.peers.stale_after must be between sync_interval and 10m")
	}
	if peers.EventBuffer < 0 || peers.EventBuffer > maxClusterPeerEventBuffer {
		return fmt.Errorf("cluster.peers.event_buffer must be between 0 and %d", maxClusterPeerEventBuffer)
	}
	if peers.MaxEventBytes < minClusterPeerEventBytes || peers.MaxEventBytes > maxClusterPeerEventBytes {
		return fmt.Errorf("cluster.peers.max_event_bytes must be between %d and %d", minClusterPeerEventBytes, maxClusterPeerEventBytes)
	}
	return nil
}

// clusterAllowedHostSet normalizes cluster.allowed_hosts the same way the
// relay scheduler does: URL entries contribute their host, and matching is
// case-insensitive.
func clusterAllowedHostSet(hosts []string) map[string]struct{} {
	allowed := make(map[string]struct{}, len(hosts))
	for _, entry := range hosts {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if u, err := url.Parse(entry); err == nil && u.Host != "" {
			entry = u.Host
		}
		allowed[strings.ToLower(entry)] = struct{}{}
	}
	return allowed
}

// validateQuotaScope checks quota.scope. The cluster scope needs peer usage,
// so it requires cluster.peers while quota is enforced.
func validateQuotaScope(quota QuotaConfig, cluster ClusterConfig) error {
	switch quota.Scope {
	case "", QuotaScopeLocal:
		return nil
	case QuotaScopeCluster:
		if quota.Enabled && !cluster.Peers.Enabled {
			return fmt.Errorf("quota.scope cluster requires cluster.peers to be enabled")
		}
		return nil
	default:
		return fmt.Errorf("quota.scope must be local or cluster")
	}
}
