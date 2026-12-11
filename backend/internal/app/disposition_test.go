package app

import (
	"strings"
	"testing"
)

func TestOvpnDisposition(t *testing.T) {
	cases := []struct {
		name, devName, label string
		wantASCII            string // 兼容字段（不含引号）
		wantStar             string // filename* 前缀片段
	}{
		{"中文设备名", "手机验证机", "dev-9", "dev-9.ovpn", "UTF-8''%E6%89%8B%E6%9C%BA%E9%AA%8C%E8%AF%81%E6%9C%BA.ovpn"},
		{"非法字符替换", `a/b\c:d*e?f"g<h>i|j`, "dev", "dev.ovpn", "UTF-8''a_b_c_d_e_f_g_h_i_j.ovpn"},
		{"空设备名回退label", "  ..  ", "dev-1", "dev-1.ovpn", "UTF-8''dev-1.ovpn"},
		{"label全非法再回退", "机器", "--", "device.ovpn", "UTF-8''%E6%9C%BA%E5%99%A8.ovpn"},
		{"空格与点尾", "我的 vpn.", "dev", "dev.ovpn", "UTF-8''%E6%88%91%E7%9A%84%20vpn.ovpn"},
	}
	for _, c := range cases {
		got := ovpnDisposition(c.devName, c.label)
		if !strings.Contains(got, `filename="`+c.wantASCII+`"`) {
			t.Errorf("%s: 缺 ASCII 兼容名 %q, got %s", c.name, c.wantASCII, got)
		}
		if !strings.Contains(got, "filename*="+c.wantStar) {
			t.Errorf("%s: 缺 filename* %q, got %s", c.name, c.wantStar, got)
		}
		if !strings.HasPrefix(got, "attachment; ") {
			t.Errorf("%s: 非 attachment, got %s", c.name, got)
		}
	}
}
