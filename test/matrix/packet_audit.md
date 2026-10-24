# Offline packet audit

`packet_audit.py` inventories retained version-1 kernels evidence without
executing binaries, checkers or guests. The original `acceptance.py` remains
unchanged and supplies the structural checks, including resource caps,
unfiltered inventory, ownership, timeouts, kernel findings and teardown.

From the repository root:

```sh
nice -n 10 python3 -B test/matrix/packet_audit.py \
  --packet /path/to/evidence/packet.json \
  --out /path/to/evidence/new-audit.json --offline
nice -n 10 python3 -B -m unittest discover -s test/matrix -p test_packet_audit.py -v
```

The output must be a new file outside the checkout. Existing inputs and
reports are preserved. Evidence references must be relative paths contained
in the packet directory. The selected packet directory and checkout ancestors
are resolved first, so a relative `--packet ../evidence/packet.json` and symlinked
ancestors work. Within the packet directory every directory component and
regular file is opened without following symlinks, including the packet leaf;
special files are rejected before reading. Reads
are cached as byte snapshots so parsing and hashing use the same bytes.
Each referenced artifact is checked against its SHA256, including references
nested in JSON. The report binds the packet, every consumed artifact and the
audit implementation to SHA256. This is file integrity evidence, not proof of
how binaries were built or where observations were collected.

The report has independent `initial_pair_complete` and `six_cell_complete`
fields. Only a six-run, three-pair packet's first pair is checked as an
initial-stage projection; its receipt is checked against the full body.
Every other packet is passed unchanged to the original initial-stage checks,
so extra runs or pairs cannot be hidden. An initial-only packet can be
structurally valid with four cells still outstanding. `unsupported` retains
the original skip and reason; blocked checks are listed separately in
`missing`. All diagnostic failures remain visible in the stage checks.

Every invocation reports `status: HOLD`, `qualified: false` and
`release_complete: false`, and exits 2. `format_valid` reports only evidence
structure. Even a complete packet labelled live cannot earn live qualification
through this offline command. Authentic provenance, original frozen manifests,
trusted runner observations and decisions remain external obligations; a
synthetic packet cannot satisfy them. No release or persistence claim follows
from a format control. This command has no online mode.
