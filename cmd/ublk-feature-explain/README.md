# Feature explanation

`go run ./cmd/ublk-feature-explain -requested 0x80 -supported report.json`
reads a JSON object such as `{"flags":0,"known":true}`. Flags are unsigned
64-bit decimal numbers in the report; the requested argument also accepts 0x
hexadecimal. The result is JSON with requested, effective, missing and unknown
bit masks and a conflict reason. Effective is zero on refusal. With an unknown
report, all requested bits are unknown, even if included in the tentative flags; a successful negotiation does not establish host support. Conflict
checking precedes missing-feature refusal, and missing bits are still reported
when both are present. No host capability is probed.
