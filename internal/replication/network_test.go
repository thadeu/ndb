package replication_test

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

// link is the network part of a copy or of a connected copy in GET
// /_replication.
type link struct {
	Database        string     `json:"database"`
	Role            string     `json:"role"`
	Term            uint64     `json:"term"`
	RemoteAddr      string     `json:"remote_addr"`
	ConnectedAt     *time.Time `json:"connected_at"`
	LastHeartbeatAt *time.Time `json:"last_heartbeat_at"`
	RTTMs           float64    `json:"rtt_ms"`
	RecordsPerS     float64    `json:"records_per_s"`
	BytesPerS       float64    `json:"bytes_per_s"`
	Copies          []link     `json:"copies"`
}

func replicationOf(t *testing.T, n *node) []link {
	t.Helper()

	var out struct {
		Databases []link `json:"databases"`
	}

	body := n.must("GET", "/_replication", "", "")

	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}

	return out.Databases
}

func checkLink(t *testing.T, side string, l link) {
	t.Helper()

	if _, _, err := net.SplitHostPort(l.RemoteAddr); err != nil {
		t.Errorf("%s: remote_addr %q is not host:port", side, l.RemoteAddr)
	}

	if l.ConnectedAt == nil || time.Since(*l.ConnectedAt) > time.Minute {
		t.Errorf("%s: connected_at = %v", side, l.ConnectedAt)
	}

	if l.LastHeartbeatAt == nil || l.LastHeartbeatAt.Before(*l.ConnectedAt) {
		t.Errorf("%s: last_heartbeat_at = %v", side, l.LastHeartbeatAt)
	}

	if l.RTTMs <= 0 || l.RTTMs > 5000 {
		t.Errorf("%s: rtt_ms = %g", side, l.RTTMs)
	}

	if l.RecordsPerS <= 0 || l.BytesPerS <= 0 {
		t.Errorf("%s: records_per_s = %g, bytes_per_s = %g", side, l.RecordsPerS, l.BytesPerS)
	}
}

func TestNetworkNumbersOfALink(t *testing.T) {
	owner, cp, c := pair(t)

	for i := range 20 {
		owner.must("POST", "/a/_doc", "", `{"_id":"`+string(rune('a'+i))+`"}`)
	}

	sameData(t, owner.db, cp.db)
	eventually(t, "an rtt on both sides", func() bool {
		if c.Status().RTTMs <= 0 {
			return false
		}

		dbs := replicationOf(t, owner)

		return len(dbs) > 0 && len(dbs[0].Copies) == 1 && dbs[0].Copies[0].RTTMs > 0
	})

	copySide := replicationOf(t, cp)[0]

	if copySide.Role != "copy" {
		t.Fatalf("role = %s", copySide.Role)
	}

	checkLink(t, "copy", copySide)

	if copySide.RemoteAddr != owner.addr {
		t.Errorf("remote_addr of the copy = %s, want %s", copySide.RemoteAddr, owner.addr)
	}

	peer := replicationOf(t, owner)[0].Copies[0]

	checkLink(t, "owner", peer)

	if peer.Term != copySide.Term {
		t.Errorf("term of the owner side %d, of the copy %d", peer.Term, copySide.Term)
	}

	body := string(cp.must("GET", "/_metrics", "", ""))

	for _, want := range []string{
		`ndb_replication_rtt_seconds{database="default"}`,
		`ndb_replication_records_total{database="default"}`,
		`ndb_replication_bytes_total{database="default"}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in the metrics", want)
		}
	}
}

func TestAPingOfAnUnknownPeer(t *testing.T) {
	owner := startNode(t, t.TempDir(), testKey).attach()

	status, body, _ := owner.do("GET", "/_replication/ping?peer=99&rtt_ms=1", "", "")

	if status != 404 {
		t.Fatalf("status %d %s", status, body)
	}

	for _, q := range []string{"peer=x", "peer=1&rtt_ms=x", "peer=1&rtt_ms=-1"} {
		status, body, _ = owner.do("GET", "/_replication/ping?"+q, "", "")

		if status != 400 {
			t.Fatalf("%s: status %d %s", q, status, body)
		}
	}
}

func TestADownCopyHasNoCurrentLink(t *testing.T) {
	owner, _, c := pair(t)

	eventually(t, "connected", func() bool { return c.Status().ConnectedAt != nil })

	owner.stop()

	eventually(t, "down", func() bool { return c.Status().State == "down" })

	if st := c.Status(); st.RemoteAddr != "" || st.ConnectedAt != nil {
		t.Fatalf("a down copy shows a link: %+v", st)
	}
}
