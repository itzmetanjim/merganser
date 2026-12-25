#!/bin/sh
# Fetches the fonts, icons and scripts that the pages use and puts the needed
# parts into internal/web/assets/vendor. Run it to update them; the result is
# kept in the repository, so building needs neither this nor npm.
set -eu
out=$(cd "$(dirname "$0")/.." && pwd)/internal/web/assets/vendor
icons=$(cd "$(dirname "$0")" && pwd)/icons.txt
tmp=$(mktemp -d)
cd "$tmp"
npm init -y >/dev/null
npm install --ignore-scripts --no-audit --no-fund --silent \
	@fontsource-variable/hanken-grotesk@6 @fontsource/commit-mono@6 \
	lucide-static@1 katex@0.19 mermaid@13
m=node_modules
mkdir -p "$out/katex/fonts" "$out/fonts"
for s in latin latin-ext; do
	cp "$m/@fontsource-variable/hanken-grotesk/files/hanken-grotesk-$s-wght-normal.woff2" "$out/fonts/"
	cp "$m/@fontsource-variable/hanken-grotesk/files/hanken-grotesk-$s-wght-italic.woff2" "$out/fonts/"
done
for f in latin-400-normal latin-400-italic latin-700-normal; do
	cp "$m/@fontsource/commit-mono/files/commit-mono-$f.woff2" "$out/fonts/"
done
cp "$m/@fontsource-variable/hanken-grotesk/LICENSE" "$out/fonts/hanken-grotesk-LICENSE.txt"
cp "$m/@fontsource/commit-mono/LICENSE" "$out/fonts/commit-mono-LICENSE.txt"
cp "$m/katex/dist/katex.min.js" "$m/katex/dist/katex.min.css" "$m/katex/LICENSE" "$out/katex/"
cp "$m"/katex/dist/fonts/*.woff2 "$out/katex/fonts/"
cp "$m/mermaid/dist/mermaid.min.js" "$out/mermaid.min.js"
cp "$m/mermaid/LICENSE" "$out/mermaid-LICENSE.txt"
cp "$m/lucide-static/LICENSE" "$out/icons-LICENSE.txt"
{
	echo '<svg xmlns="http://www.w3.org/2000/svg">'
	grep -v '^#' "$icons" | while read -r name from; do
		[ -n "$name" ] || continue
		f=$m/lucide-static/icons/${from:-$name}.svg
		[ -f "$f" ] || { echo "no icon ${from:-$name}" >&2; continue; }
		printf '<symbol id="%s" viewBox="0 0 24 24">' "$name"
		sed -e '/<!--/d' -e 's/^ *//' "$f" | tr '\n' ' ' | sed -e 's/^[^>]*> *//' -e 's#</svg>.*##' -e 's/ *$//' -e 's/ *\/>/\/>/g' -e 's/> </></g'
		echo '</symbol>'
	done
	echo '</svg>'
} > "$out/icons.svg"
rm -rf "$tmp"
