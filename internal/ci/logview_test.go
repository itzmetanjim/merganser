package ci

import (
	"strings"
	"testing"
)

func TestView(t *testing.T) {
	in := "2026-12-26T00:20:55.8286888Z ##[group]Run <b>\n2026-12-26T00:20:55.8286888Z \x1b[36;1mls\x1b[0m & go\n2026-12-26T00:20:55.8286888Z ##[endgroup]\n2026-12-26T00:20:55.8286888Z see https://example.org/a?b=1.\nno time\n2026-12-26T00:20:55.8286888Z ##[error]bad\n"
	h, n := view([]byte(in), 3, 1, true)
	s := string(h)
	for _, x := range []string{`<details class="g"><summary>Run &lt;b&gt;</summary>`, `<span class="ab f6">ls</span> &amp; go`, `</details>`, `href="https://example.org/a?b=1"`, `id="s3-l3"`, `no time`, `class="bad">Error: bad`, `title="00:20:55"`} {
		if !strings.Contains(s, x) {
			t.Errorf("%s isn't in %s", x, s)
		}
	}
	if n != 5 {
		t.Error("next line", n)
	}
	if s := paint("\x1b[38;5;196mred\x1b[39m \x1b[48;2;1;2;3mx\x1b[m\x1b[2Ky\x1b]0;title\x07z"); s != `<span style="color:#ff0000">red</span> <span style="background:#010203">x</span>yz` {
		t.Error(s)
	}
}
