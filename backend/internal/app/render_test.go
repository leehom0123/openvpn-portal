package app

import (
	"strings"
	"testing"

	"github.com/leehom0123/openvpn-portal/backend/internal/pki"
)

// OpenVPN 2.6 要求 inline 段结束标签独占一行。
func TestRenderOVPNInlineBlocks(t *testing.T) {
	a := &App{}
	issue := &pki.IssueResult{
		CertPEM: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----",
		KeyPEM:  "-----BEGIN PRIVATE KEY-----\nBBBB\n-----END PRIVATE KEY-----",
	}
	a.caPEM = "-----BEGIN CERTIFICATE-----\nCCCC\n-----END CERTIFICATE-----"
	out := a.renderOVPN(issue, "auto")
	if !strings.Contains(out, "proto udp") {
		t.Fatal("auto 应渲染默认 proto udp（服务器 tcp4-server 时客户端可自动回退 TCP）")
	}
	if !strings.Contains(a.renderOVPN(issue, "tcp"), "proto tcp-client") {
		t.Fatal("transport=tcp 应渲染 proto tcp-client")
	}
	for _, tag := range []string{"</ca>", "</cert>", "</key>"} {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, tag) && strings.TrimSpace(line) != tag {
				t.Fatalf("结束标签未独占一行: %q", line)
			}
		}
		if !strings.Contains(out, "\n"+tag) && !strings.HasSuffix(out, tag) {
			t.Fatalf("缺少独占一行的 %s", tag)
		}
	}
	if strings.Contains(out, "verify-x509-name ''") {
		t.Fatal("SERVER_CN 为空时应删除 verify-x509-name 行")
	}
	// webauth 不用口令凭据；auth-user-pass 会让 OpenVPN Connect 移动端导入时强制填用户名密码
	for _, line := range []string{"auth-user-pass", "auth-nocache"} {
		if strings.Contains(out, line) {
			t.Fatalf("模板不应包含 %s（webauth 模式下 Connect 会强制要求口令）", line)
		}
	}
}
