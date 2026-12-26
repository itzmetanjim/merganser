package supply

import (
	"fmt"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, v := range []struct{ path, text, want string }{
		{"package-lock.json", `{"lockfileVersion":3,"packages":{"":{"dependencies":{"a":"^1"}},"node_modules/a":{"version":"1.2.3"},"node_modules/@s/b":{"version":"2.0.0","dev":true},"node_modules/a/node_modules/c":{"version":"3.0.0"},"node_modules/w":{"link":true}}}`, "npm @s/b 2.0.0 dev|npm a 1.2.3 direct|npm c 3.0.0"},
		{"x/npm-shrinkwrap.json", `{"dependencies":{"a":{"version":"1.0.0","dependencies":{"b":{"version":"2.0.0"}}}}}`, "npm a 1.0.0 direct|npm b 2.0.0"},
		{"yarn.lock", "# yarn lockfile v1\n\n\"@s/a@^1.0.0\", \"@s/a@^1.1.0\":\n  version \"1.1.2\"\n  resolved \"x\"\n\nb@~2:\n  version \"2.0.1\"\n", "npm @s/a 1.1.2|npm b 2.0.1"},
		{"yarn.lock", "__metadata:\n  version: 8\n\n\"a@npm:^1.0.0\":\n  version: 1.4.0\n  resolution: \"a@npm:1.4.0\"\n\n\"me@workspace:.\":\n  version: 0.0.0-use.local\n", "npm a 1.4.0"},
		{"pnpm-lock.yaml", "lockfileVersion: '9.0'\nimporters:\n  .:\n    dependencies:\n      a: {specifier: ^1, version: 1.0.0}\npackages:\n  a@1.0.0: {}\n  '@s/b@2.0.0(a@1.0.0)': {}\n", "npm @s/b 2.0.0|npm a 1.0.0 direct"},
		{"bun.lock", "{\"workspaces\":{\"\":{\"dependencies\":{\"a\":\"^1\"},}},\"packages\":{\"a\":[\"a@1.0.0\",\"\",{},\"x\"],}}", "npm a 1.0.0 direct"},
		{"package.json", `{"dependencies":{"a":"^1"},"devDependencies":{"b":"2"}}`, "npm a ^1 direct|npm b 2 dev direct"},
		{"go.mod", "module x\n\nrequire (\n\ta.b/c v1.2.3\n\td.e/f v0.1.0 // indirect\n)\n", "go a.b/c 1.2.3 direct|go d.e/f 0.1.0"},
		{"requirements-dev.txt", "# x\n-r other.txt\nFoo_Bar[extra]==1.0 ; python_version > '3'\nbaz>=2,<3\nq==1.2 --hash=sha256:abc\n", "pip Foo_Bar 1.0 direct|pip baz >=2,<3 direct|pip q 1.2 direct"},
		{"uv.lock", "[[package]]\nname = \"a\"\nversion = \"1.0\"\nsource = { registry = \"x\" }\n[[package]]\nname = \"me\"\nversion = \"0\"\nsource = { editable = \".\" }\ndependencies = [{ name = \"a\" }]\n", "pip a 1.0 direct"},
		{"Pipfile.lock", `{"_meta":{"hash":{"sha256":"x"}},"default":{"a":{"version":"==1.0"}},"develop":{"b":{"version":"==2.0"}}}`, "pip a 1.0|pip b 2.0 dev"},
		{"pyproject.toml", "[project]\ndependencies = [\"a>=1\", \"b==2.0\"]\n", "pip a >=1 direct|pip b 2.0 direct"},
		{"Cargo.lock", "[[package]]\nname = \"me\"\nversion = \"0.1.0\"\ndependencies = [\"a\"]\n[[package]]\nname = \"a\"\nversion = \"1.0.0\"\nsource = \"registry+x\"\n[[package]]\nname = \"b\"\nversion = \"2.0.0\"\nsource = \"registry+x\"\n", "rust a 1.0.0 direct|rust b 2.0.0"},
		{"Gemfile.lock", "GEM\n  remote: https://rubygems.org/\n  specs:\n    a (1.0.0)\n      b (>= 1)\n    b (2.1.0-x86_64-linux)\n\nDEPENDENCIES\n  a (~> 1)\n", "rubygems a 1.0.0 direct|rubygems b 2.1.0"},
		{"composer.lock", `{"packages":[{"name":"a/b","version":"v1.0"}],"packages-dev":[{"name":"c/d","version":"2.0"}]}`, "composer a/b 1.0|composer c/d 2.0 dev"},
		{"pom.xml", "<project><properties><v>1.5</v></properties><dependencies><dependency><groupId>g</groupId><artifactId>a</artifactId><version>${v}</version></dependency><dependency><groupId>g</groupId><artifactId>t</artifactId><version>[1,2)</version><scope>test</scope></dependency></dependencies></project>", "maven g:a 1.5 direct|maven g:t [1,2) dev direct"},
		{"gradle.lockfile", "# x\ng:a:1.0=compileClasspath,runtimeClasspath\ng:t:2.0=testCompileClasspath\nempty=\n", "maven g:a 1.0|maven g:t 2.0 dev"},
		{"packages.lock.json", `{"dependencies":{"net8.0":{"A":{"type":"Direct","resolved":"1.0.0"},"B":{"type":"Transitive","resolved":"2.0.0"}}}}`, "nuget A 1.0.0 direct|nuget B 2.0.0"},
		{"src/App.csproj", `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0" /><PackageReference Include="B"><Version>2.0.0</Version></PackageReference></ItemGroup></Project>`, "nuget A 1.0.0 direct|nuget B 2.0.0 direct"},
		{"mix.lock", "%{\n  \"a\": {:hex, :a, \"1.0.0\", \"x\", [:mix], [], \"hexpm\", \"y\"},\n}\n", "erlang a 1.0.0"},
		{"pubspec.lock", "packages:\n  a:\n    dependency: \"direct main\"\n    source: hosted\n    version: \"1.0.0\"\n", "pub a 1.0.0 direct"},
		{".forge/workflows/ci.yml", "jobs:\n  a:\n    steps:\n      - uses: actions/checkout@v5\n      - uses: ./local\n      - name: x\n        uses: \"o/r/sub@abc\" # v1\n", "actions actions/checkout 5 direct|actions o/r/sub abc direct"},
		{"Cargo.lock", "not toml [", ""},
		{"package-lock.json", `[1]`, ""},
	} {
		_, l := Parse(v.path, []byte(v.text))
		var s []string
		for _, d := range l {
			x := fmt.Sprintf("%s %s %s%s", d.Eco, d.Name, d.Version, d.Range)
			if d.Dev {
				x += " dev"
			}
			if d.Direct {
				x += " direct"
			}
			s = append(s, x)
		}
		if got := strings.Join(s, "|"); got != v.want {
			t.Errorf("%s:\n got %s\nwant %s", v.path, got, v.want)
		}
	}
	if Known("node_modules/a/package.json") || Known("README.md") {
		t.Error("a copy counts")
	}
	if l := Wanted([]string{"package.json", "package-lock.json", "b/package.json", "README.md"}); strings.Join(l, " ") != "package-lock.json b/package.json" {
		t.Error(l)
	}
	for d, want := range map[Dep]string{{Eco: "npm", Name: "@s/a", Version: "1"}: "pkg:npm/%40s/a@1", {Eco: "maven", Name: "g:a", Version: "1"}: "pkg:maven/g/a@1"} {
		if d.Purl() != want {
			t.Error(d.Purl())
		}
	}
}
