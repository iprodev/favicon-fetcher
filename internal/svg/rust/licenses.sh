#!/bin/sh
# Lists the libraries that are part of ../engine, with their licenses.
set -eu
cd "$(dirname "$0")"

echo "The code in this directory was made from the following Rust libraries, and from
the Rust standard library (MIT OR Apache-2.0), copyright by the contributors to
the Rust project."
cargo tree --locked --target wasm32-unknown-unknown -e normal,no-proc-macro --prefix none --format '{p}|{l}' |
	sed 's/ (\*)//; s/ (proc-macro)//' | sort -u | grep -v '^svgengine ' |
	while IFS='|' read -r crate license; do
		name=${crate% v*} version=${crate##* v}
		dir=$(ls -d "${CARGO_HOME:-$HOME/.cargo}"/registry/src/*/"$name-$version")
		printf '\n%s\n%s %s (%s)\n%s\n\n' "$(printf '=%.0s' $(seq 80))" "$name" "$version" "$license" "$(printf '=%.0s' $(seq 80))"
		# Of two licenses to choose from, the shorter one is enough.
		for file in LICENSE-MIT LICENSE-MIT.txt LICENSE-MIT.md LICENSE LICENSE.txt LICENSE.md LICENCE COPYING UNLICENSE LICENSE-APACHE; do
			if [ -f "$dir/$file" ]; then
				cat "$dir/$file"
				break
			fi
		done
	done
