package status

import (
	"strings"
	"testing"
	"time"
)

const sampleV2 = `TIME,1732800000
TITLE,OpenVPN 2.6.13 x86_64
HEADER,CLIENT_LIST,Common Name,Real Address,Virtual Address,Virtual IPv6 Address,Bytes Received,Bytes Sent,Connected Since,Connected Since (time_t),Username,Client ID,Peer ID,Data Channel Cipher
CLIENT_LIST,libo-pc--u-0001,10.66.1.20:52311,10.99.0.71,,1234,5678,Mon Nov 29 10:00:00 2026,1732867200,u-0001,,0,AES-256-GCM
HEADER,ROUTING_TABLE,Virtual Address,Common Name,Real Address,Last Ref,Last Ref (time_t)
ROUTING_TABLE,10.99.0.71,libo-pc--u-0001,10.66.1.20:52311,Mon Nov 29 10:01:40 2026,1732867300
GLOBAL_STATS,Max clients reached: 0
END
`

func TestParseV2(t *testing.T) {
	snap, err := Parse(strings.NewReader(sampleV2))
	if err != nil {
		t.Fatal(err)
	}
	c := snap.ClientForCN("libo-pc--u-0001")
	if c == nil {
		t.Fatal("client missing")
	}
	if c.BytesRx != 1234 || c.BytesTx != 5678 {
		t.Fatalf("bytes wrong: %+v", c)
	}
	if !c.Since.Equal(time.Unix(1732867200, 0)) {
		t.Fatalf("since wrong: %v", c.Since)
	}
	rt := snap.RouteForIP("10.99.0.71")
	if rt == nil || rt.CommonName != "libo-pc--u-0001" {
		t.Fatalf("route wrong: %+v", rt)
	}
	if snap.Updated.IsZero() {
		t.Fatal("updated zero")
	}
}

func TestParseIncomplete(t *testing.T) {
	for _, input := range []string{"TITLE,x\nEND\n", strings.TrimSuffix(sampleV2, "END\n")} {
		if _, err := Parse(strings.NewReader(input)); err == nil {
			t.Fatal("accepted incomplete status report")
		}
	}
}
