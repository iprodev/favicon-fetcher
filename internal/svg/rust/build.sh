#!/bin/sh
# Rebuilds ../engine from this crate. Rust is installed by rustup in the version
# that rust-toolchain.toml names, so the result is always the same.
set -eu
cd "$(dirname "$0")"

# The names of source files are part of the engine. They must not depend on the
# computer.
registry=${CARGO_HOME:-$HOME/.cargo}/registry/src
cargo fetch --locked
RUSTFLAGS="-C link-arg=--max-memory=50331648"
for dir in "$registry"/*; do
	RUSTFLAGS="$RUSTFLAGS --remap-path-prefix=$dir=crates"
done
RUSTFLAGS="$RUSTFLAGS --remap-path-prefix=$(rustc --print sysroot)/lib/rustlib/src/rust=rust --remap-path-prefix=$PWD=engine"
export RUSTFLAGS

cargo build --release --locked
go run github.com/ncruces/wasm2go@v0.5.0 \
	-pkg engine -unsafe -interrupt -embed -tags '!lint' \
	-o ../engine/engine.go \
	target/wasm32-unknown-unknown/release/svgengine.wasm
gofmt -w ../engine/engine.go
sh licenses.sh > ../engine/LICENSES.txt
