#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
runtime="$(go env GOROOT)/lib/wasm/wasm_exec.js"
if [[ ! -f "$runtime" ]]; then
    runtime="$(go env GOROOT)/misc/wasm/wasm_exec.js"
fi
mkdir -p dist/web/{css,js}
cp node_modules/@supabase/supabase-js/dist/umd/supabase.js dist/
cp node_modules/@supabase/supabase-js/LICENSE dist/supabase-license.txt
cp public/{cloud.js,cloud-config.js} dist/
CGO_ENABLED=0 GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o dist/planner.wasm ../../cmd/study-flow
cp "$runtime" dist/wasm_exec.js
cp node_modules/sql.js/dist/sql-wasm.{js,wasm} dist/
cp node_modules/sql.js/LICENSE dist/sql-license.txt
cp ../../cmd/study-flow/web/css/*.css dist/web/css/
cp ../../cmd/study-flow/web/js/{calendar,forms,app,import}.js dist/web/js/
cp public/{index.html,style.css,privacy.html,example.js,plan.html,plan.js,worker.js,planner.css,google.js} dist/
