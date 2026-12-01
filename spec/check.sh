#!/bin/sh
# Model-checks RedisTop.tla with TLC in a Java container, so the host needs only Docker.
#   ./check.sh          check MC.cfg, which must pass
#   ./check.sh MC_noseq check one config with a safeguard off, which must fail
set -eu

TLA_VERSION=v1.7.4
jar_dir=${XDG_CACHE_HOME:-$HOME/.cache}/tla/$TLA_VERSION
if [ ! -f "$jar_dir/tla2tools.jar" ]; then
	mkdir -p "$jar_dir"
	curl -fsSL -o "$jar_dir/tla2tools.jar" \
		"https://github.com/tlaplus/tlaplus/releases/download/$TLA_VERSION/tla2tools.jar"
fi

cd "$(dirname "$0")"
cfg=${1:-MC}
# -deadlock turns off deadlock checks: the model stops once both budgets are spent.
docker run --rm -v "$PWD:/spec" -v "$jar_dir:/tla:ro" -w /spec eclipse-temurin:21-jre \
	java -XX:+UseParallelGC -cp /tla/tla2tools.jar tlc2.TLC \
	-deadlock -workers auto -metadir /tmp/tlc -config "$cfg.cfg" MC.tla
