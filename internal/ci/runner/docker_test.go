package runner

import (
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// TestDocker needs a daemon and the name of an image with git and node in
// FORGE_TEST_IMAGE.
func TestDocker(t *testing.T) {
	image := os.Getenv("FORGE_TEST_IMAGE")
	if image == "" {
		t.Skip("FORGE_TEST_IMAGE isn't set")
	}
	dir := repo(t, "sha256", map[string]string{"README.md": "hello\n",
		"js/action.yml":  "outputs: {o: {}}\nruns: {using: node24, main: main.js}\n",
		"js/main.js":     "require('fs').appendFileSync(process.env.GITHUB_OUTPUT, 'o=from ' + process.cwd() + '\\n')",
		"box/action.yml": "inputs: {who: {default: all}}\nruns: {using: docker, image: Dockerfile, args: ['${{ inputs.who }}', two words]}\n",
		"box/Dockerfile": "FROM " + image + "\nCOPY go.sh /go.sh\nENTRYPOINT [\"/bin/sh\", \"/go.sh\"]\n",
		"box/go.sh":      "echo \"boxed $1 $2 $INPUT_WHO in $PWD with $(cat README.md)\"\necho boxed=yes >> $GITHUB_OUTPUT\n"})
	b, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	git, _ := exec.LookPath("git")
	h := &http.Server{Handler: &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"}, InheritEnv: []string{"PATH", "HOME"}}}
	go h.Serve(l)
	defer h.Close()
	from := fmt.Sprintf("http://host.docker.internal:%d/.git", l.Addr().(*net.TCPAddr).Port)
	yml := `
jobs:
  a:
    runs-on: x
    container: {image: ` + image + `, env: {INSIDE: "yes"}, volumes: ["cache:/kept"], options: --hostname boxy}
    services:
      web: {image: ` + image + `, options: "--entrypoint node", command: "-e \"require('http').createServer((q,r)=>r.end('served')).listen(80)\""}
    env: {TOP: top}
    steps:
      - uses: actions/checkout@v4
      - {id: s, run: 'echo "$INSIDE $TOP $(cat /proc/sys/kernel/hostname) $PWD"; cat README.md; echo word=low >> $GITHUB_OUTPUT; echo "SET=set" >> $GITHUB_ENV; echo made > made.txt'}
      - run: echo "${{ steps.s.outputs.word }} $SET ${{ job.container.id != '' }}"; ls /var/run/docker.sock || echo no socket
      - {id: j, uses: ./js}
      - {id: b, uses: ./box, with: {who: tess}}
      - run: echo "js ${{ steps.j.outputs.o }}, box ${{ steps.b.outputs.boxed }}"
      - run: node -e "fetch('http://web').then(r=>r.text()).then(console.log)"
      - {uses: "docker://` + image + `", with: {entrypoint: /bin/sh, args: "-c \"cat made.txt\""}}
`
	set := func(k *Task) {
		g := k.Context["github"].(map[string]any)
		g["clone_from"], g["sha"] = from, strings.TrimSpace(string(b))
		k.Strict = true
	}
	r := do(t, yml, set)
	if r.end != "success" {
		t.Errorf("%s:\n%s", r.end, r.log)
	}
	r.has(t, "yes top boxy /__w/tidepool/tidepool", "low set true", "no socket", "js from /__w/tidepool/tidepool, box yes", "boxed tess two words tess in /github/workspace with hello", "served", "made")
	if o, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=merganser").Output(); len(o) != 0 {
		t.Errorf("containers stayed: %s", o)
	}
	// Without a container of its own, a job finds its services at localhost,
	// and another job with the same port isn't in the way.
	web := func(say string) string {
		return `{image: ` + image + `, options: "--entrypoint node", command: "-e \"require('http').createServer((q,r)=>r.end('` + say + `')).listen(8123)\""`
	}
	near := `
jobs:
  a:
    runs-on: x
    services:
      one: ` + web("first") + `, ports: ["8123:8123"]}
      two: ` + web("second") + `, ports: ["8124:8123"]}
      three: ` + web("third") + `}
    steps:
      - run: |
          for u in localhost:${{ job.services.one.ports['8123'] }} one:8123 two:8123 three:8123; do node -e "fetch('http://$u').then(r=>r.text()).then(x=>console.log('$u', 'says', x))"; done
          sleep 2
`
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := do(t, near, func(k *Task) { set(k); k.Image = image })
			if r.end != "success" {
				t.Errorf("%s:\n%s", r.end, r.log)
			}
			r.has(t, "localhost:8123 says first", "one:8123 says first", "two:8123 says second", "three:8123 says third", "The service two doesn't answer at localhost: port 8124 can't lead to 8123 here. Reach it as two:8123.")
		}()
	}
	wg.Wait()
	for _, x := range []string{"options: --privileged", "volumes: ['/:/host']", "options: '-v /:/host'", "options: '--pid=host'", "options: '-e A=1 --network host'"} {
		r := do(t, "\njobs:\n  a:\n    runs-on: x\n    container: {image: "+image+", "+x+"}\n    steps: [{run: echo got in}]\n", set)
		if r.end != "failure" || strings.Contains(r.log, "got in\n") && !strings.Contains(r.log, "isn't allowed") {
			t.Errorf("%s was let through:\n%s", x, r.log)
		}
	}
}
