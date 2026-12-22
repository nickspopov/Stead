# Third-party notices

Generated when the tree is built; do not edit by hand.

## Release archive (`scripts/build-release`)

The macOS archive also contains Node.js (`runtime/node/LICENSE`), a CPython build by python-build-standalone with the libraries
linked into it (`runtime/python/LICENSES.rst`), the npm packages the provider bridge uses, each with its licence file in
`provider/node_modules` (copies of those that npm omits: `third_party/npm-licenses/`), and the licence texts of the Go modules in `licenses/`.

## Desktop and web frontend (bundled in `desktop/frontend/dist`)

The built frontend in `desktop/frontend/dist/` contains third-party JavaScript and is embedded in the desktop app and
served by the web gateway. Vite writes the license text of every bundled package to
[`desktop/frontend/dist/THIRD-PARTY-LICENSES.md`](desktop/frontend/dist/THIRD-PARTY-LICENSES.md), which ships with it.

## Wails (vendored in `third_party/wails/v2`)

Wails v2.17.1, MIT License: [`third_party/wails/v2/LICENSE`](third_party/wails/v2/LICENSE). Local patch: `third_party/wails/STEAD-PATCHES.md`.

## Go modules (downloaded at build time, compiled into `stead`, `stead-tui` and the desktop app)

Listed for macOS builds. The full license texts are in each module's source.

| Module | Version | License |
|---|---|---|
| github.com/atotto/clipboard | v0.1.4 | BSD-3-Clause |
| github.com/aymanbagabas/go-osc52/v2 | v2.0.1 | MIT |
| github.com/charmbracelet/bubbles | v1.0.0 | MIT |
| github.com/charmbracelet/bubbletea | v1.3.10 | MIT |
| github.com/charmbracelet/colorprofile | v0.4.1 | MIT |
| github.com/charmbracelet/lipgloss | v1.1.0 | MIT |
| github.com/charmbracelet/x/ansi | v0.11.6 | MIT |
| github.com/charmbracelet/x/cellbuf | v0.0.15 | MIT |
| github.com/charmbracelet/x/term | v0.2.2 | MIT |
| github.com/clipperhouse/displaywidth | v0.9.0 | MIT |
| github.com/clipperhouse/stringish | v0.1.1 | MIT |
| github.com/clipperhouse/uax29/v2 | v2.5.0 | MIT |
| github.com/coder/websocket | v1.8.15 | ISC |
| github.com/dustin/go-humanize | v1.1.0 | MIT |
| github.com/google/jsonschema-go | v0.4.3 | MIT |
| github.com/google/uuid | v1.6.0 | BSD-3-Clause |
| github.com/leaanthony/go-ansi-parser | v1.6.1 | MIT |
| github.com/leaanthony/slicer | v1.6.0 | MIT |
| github.com/leaanthony/u | v1.1.1 | MIT |
| github.com/lucasb-eyer/go-colorful | v1.3.0 | MIT |
| github.com/mattn/go-isatty | v0.0.24 | MIT |
| github.com/mattn/go-runewidth | v0.0.19 | MIT |
| github.com/modelcontextprotocol/go-sdk | v1.8.0 | Apache-2.0 |
| github.com/muesli/ansi | v0.0.0-20230316100256-276c6243b2f6 | MIT |
| github.com/muesli/cancelreader | v0.2.2 | MIT |
| github.com/muesli/termenv | v0.16.0 | MIT |
| github.com/ncruces/go-strftime | v1.1.0 | MIT |
| github.com/pkg/errors | v0.9.1 | BSD-2-Clause |
| github.com/remyoudompheng/bigfft | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause |
| github.com/rivo/uniseg | v0.4.7 | MIT |
| github.com/robfig/cron/v3 | v3.0.1 | MIT |
| github.com/segmentio/asm | v1.1.3 | MIT |
| github.com/segmentio/encoding | v0.5.4 | MIT |
| github.com/xo/terminfo | v0.0.0-20220910002029-abceb7e1c41e | MIT |
| github.com/yosida95/uritemplate/v3 | v3.0.2 | BSD-3-Clause |
| golang.org/x/image | v0.47.0 | BSD-3-Clause |
| golang.org/x/oauth2 | v0.35.0 | BSD-3-Clause |
| golang.org/x/sync | v0.24.0 | BSD-3-Clause |
| golang.org/x/sys | v0.49.0 | BSD-3-Clause |
| golang.org/x/time | v0.15.0 | BSD-3-Clause |
| gopkg.in/yaml.v3 | v3.0.1 | Apache-2.0 |
| modernc.org/libc | v1.79.0 | BSD-3-Clause AND MIT |
| modernc.org/mathutil | v1.7.1 | BSD-3-Clause |
| modernc.org/memory | v1.12.1 | BSD-3-Clause AND see LICENSE-LOGO |
| modernc.org/sqlite | v1.61.1 | Apache-2.0 AND BSD-3-Clause AND MIT AND see LICENSE-SQLITE |

## Provider bridge npm packages (installed by `npm ci` in `provider/`, not included in this repository)

| Package | Version | License |
|---|---|---|
| @anthropic-ai/sdk | 0.129.0 | MIT |
| @aws-sdk/client-bedrock-runtime | 3.1127.0 | Apache-2.0 |
| @aws-sdk/core | 3.979.1 | Apache-2.0 |
| @aws-sdk/credential-provider-env | 3.972.80 | Apache-2.0 |
| @aws-sdk/credential-provider-http | 3.972.82 | Apache-2.0 |
| @aws-sdk/credential-provider-ini | 3.973.25 | Apache-2.0 |
| @aws-sdk/credential-provider-login | 3.972.87 | Apache-2.0 |
| @aws-sdk/credential-provider-node | 3.972.82 | Apache-2.0 |
| @aws-sdk/credential-provider-node | 3.972.92 | Apache-2.0 |
| @aws-sdk/credential-provider-process | 3.972.80 | Apache-2.0 |
| @aws-sdk/credential-provider-sso | 3.973.24 | Apache-2.0 |
| @aws-sdk/credential-provider-web-identity | 3.972.86 | Apache-2.0 |
| @aws-sdk/eventstream-handler-node | 3.972.40 | Apache-2.0 |
| @aws-sdk/middleware-eventstream | 3.972.36 | Apache-2.0 |
| @aws-sdk/middleware-websocket | 3.972.62 | Apache-2.0 |
| @aws-sdk/nested-clients | 3.997.54 | Apache-2.0 |
| @aws-sdk/signature-v4-multi-region | 3.996.51 | Apache-2.0 |
| @aws-sdk/token-providers | 3.1127.0 | Apache-2.0 |
| @aws-sdk/token-providers | 3.1161.0 | Apache-2.0 |
| @aws-sdk/types | 3.975.0 | Apache-2.0 |
| @aws-sdk/xml-builder | 3.972.42 | Apache-2.0 |
| @aws/lambda-invoke-store | 0.3.0 | Apache-2.0 |
| @babel/runtime | 7.29.10 | MIT |
| @earendil-works/pi-ai | 1.10.0 | MIT |
| @earendil-works/pi-schema | 1.10.0 | MIT |
| @earendil-works/pi-telemetry | 1.10.0 | MIT |
| @google/genai | 3.6.1 | Apache-2.0 |
| @protobufjs/aspromise | 1.1.2 | BSD-3-Clause |
| @protobufjs/base64 | 1.1.2 | BSD-3-Clause |
| @protobufjs/codegen | 2.0.5 | BSD-3-Clause |
| @protobufjs/eventemitter | 1.1.1 | BSD-3-Clause |
| @protobufjs/fetch | 1.1.1 | BSD-3-Clause |
| @protobufjs/float | 1.0.2 | BSD-3-Clause |
| @protobufjs/path | 1.1.2 | BSD-3-Clause |
| @protobufjs/pool | 1.1.0 | BSD-3-Clause |
| @protobufjs/utf8 | 1.1.2 | BSD-3-Clause |
| @smithy/core | 3.38.1 | Apache-2.0 |
| @smithy/credential-provider-imds | 4.5.2 | Apache-2.0 |
| @smithy/fetch-http-handler | 5.8.0 | Apache-2.0 |
| @smithy/node-http-handler | 4.12.1 | Apache-2.0 |
| @smithy/node-http-handler | 4.14.1 | Apache-2.0 |
| @smithy/signature-v4 | 5.7.5 | Apache-2.0 |
| @smithy/types | 4.19.0 | Apache-2.0 |
| @stablelib/base64 | 1.0.1 | MIT |
| @types/node | 26.6.11 | MIT |
| @types/retry | 0.12.0 | MIT |
| agent-base | 7.1.4 | MIT |
| agent-base | 9.0.0 | MIT |
| base64-js | 1.5.1 | MIT |
| bignumber.js | 9.3.1 | MIT |
| bowser | 2.15.0 | MIT |
| buffer-equal-constant-time | 1.0.1 | BSD-3-Clause |
| data-uri-to-buffer | 4.0.1 | MIT |
| debug | 4.4.3 | MIT |
| ecdsa-sig-formatter | 1.0.11 | Apache-2.0 |
| extend | 3.0.2 | MIT |
| fast-sha256 | 1.3.0 | Unlicense |
| fetch-blob | 3.2.0 | MIT |
| formdata-polyfill | 4.0.10 | MIT |
| gaxios | 7.3.1 | Apache-2.0 |
| gcp-metadata | 8.1.2 | Apache-2.0 |
| google-auth-library | 10.9.1 | Apache-2.0 |
| google-logging-utils | 1.1.3 | Apache-2.0 |
| http-proxy-agent | 9.1.0 | MIT |
| https-proxy-agent | 7.0.6 | MIT |
| https-proxy-agent | 9.1.0 | MIT |
| json-bigint | 1.0.0 | MIT |
| json-schema-to-ts | 3.1.1 | MIT |
| jwa | 2.0.1 | MIT |
| jws | 4.0.1 | MIT |
| long | 5.3.2 | Apache-2.0 |
| ms | 2.1.3 | MIT |
| node-domexception | 1.0.0 | MIT |
| node-fetch | 3.3.2 | MIT |
| openai | 7.59.0 | Apache-2.0 |
| p-retry | 4.6.2 | MIT |
| partial-json | 0.1.7 | MIT |
| protobufjs | 7.6.6 | BSD-3-Clause |
| proxy-agent-negotiate | 1.1.0 | MIT |
| retry | 0.13.1 | MIT |
| safe-buffer | 5.2.1 | MIT |
| standardwebhooks | 1.1.1 | MIT |
| ts-algebra | 2.0.0 | MIT |
| tslib | 2.9.1 | 0BSD |
| undici-types | 8.9.0 | MIT |
| web-streams-polyfill | 3.3.3 | MIT |
| ws | 8.23.0 | MIT |
