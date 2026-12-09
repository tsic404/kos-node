#!/usr/bin/env python3
"""Coverage gate.

Reads a Go coverage profile (mode: set, count or atomic) and fails unless the
exact covered / total statement ratio is at least the threshold. The gate judges
the raw counts, not the per-function percentages `go tool cover` rounds to one
decimal -- those can display a true 79.9x% as 80.0% and let it pass.

Usage: check_coverage.py <profile> <threshold-percent>

Exit codes: 0 coverage meets the threshold; 1 coverage below threshold or the
report/threshold is unusable.
"""

import math
import re
import sys

# A block is "file:startLine.startCol,endLine.endCol". The file part may itself
# carry a colon (a Windows drive), so only the trailing position is validated.
BLOCK = re.compile(r"^.+:\d+\.\d+,\d+\.\d+$")
MODES = {"set", "count", "atomic"}


def main(argv: list[str]) -> int:
    if len(argv) != 3:
        print(f"usage: {argv[0]} <profile> <threshold-percent>", file=sys.stderr)
        return 1

    profile_path, threshold_text = argv[1], argv[2]

    try:
        threshold = float(threshold_text)
    except ValueError:
        print(f"coverage: COVERAGE_THRESHOLD must be a number, got {threshold_text!r}", file=sys.stderr)
        return 1
    # NaN compares false against every ratio and an infinite threshold can never
    # be met: either would turn the gate into a verdict that ignores the report,
    # so refuse them outright.
    if not math.isfinite(threshold):
        print(f"coverage: COVERAGE_THRESHOLD must be a finite number, got {threshold_text!r}", file=sys.stderr)
        return 1
    # A ratio is a percentage in [0, 100]: a negative threshold would let even
    # 0% coverage pass, and one above 100 can never be met.
    if not 0.0 <= threshold <= 100.0:
        print(f"coverage: COVERAGE_THRESHOLD must be between 0 and 100, got {threshold_text!r}", file=sys.stderr)
        return 1

    try:
        with open(profile_path, encoding="utf-8") as handle:
            lines = handle.read().splitlines()
    except OSError as error:
        print(f"coverage: cannot read the profile: {error}", file=sys.stderr)
        return 1

    if not lines or not lines[0].startswith("mode:"):
        print("coverage: not a Go coverage profile (missing the mode header)", file=sys.stderr)
        return 1
    if lines[0].split(":", 1)[1].strip() not in MODES:
        print(f"coverage: unsupported profile mode: {lines[0]!r}", file=sys.stderr)
        return 1

    total = covered = 0
    # One profile run across several test binaries can list the same block once
    # per binary, with different hit counts. Go merges a block to the highest
    # hit count any binary recorded, so a block is covered when any binary
    # executed it; judge each distinct block once on its merged hits rather than
    # once per occurrence (which would inflate the total).
    merged_hits: dict[str, int] = {}
    merged_statements: dict[str, int] = {}
    for line in lines[1:]:
        fields = line.split()
        # "file:startLine.startCol,endLine.endCol numStatements hitCount": a line
        # that does not have exactly those three parts is unusable, including a
        # blank line and an extra trailing field.
        if len(fields) != 3 or not BLOCK.match(fields[0]):
            print(f"coverage: corrupt profile line: {line!r}", file=sys.stderr)
            return 1
        try:
            statements = int(fields[1])
            hits = int(fields[2])
        except ValueError:
            print(f"coverage: corrupt profile line: {line!r}", file=sys.stderr)
            return 1
        # Go may emit a zero-statement block (an empty loop body) and always
        # writes a non-negative hit count; a negative value is not a coverage
        # profile.
        if statements < 0 or hits < 0:
            print(f"coverage: corrupt profile line: {line!r}", file=sys.stderr)
            return 1
        block = fields[0]
        if block in merged_statements and merged_statements[block] != statements:
            # The same block cannot carry two statement counts: a report that
            # disagrees with itself is unusable, and guessing which count to
            # trust would let it pick a denominator that passes.
            print(f"coverage: conflicting statement counts for {block}: {merged_statements[block]} and {statements}", file=sys.stderr)
            return 1
        merged_statements[block] = statements
        merged_hits[block] = max(merged_hits.get(block, 0), hits)
    for block, statements in merged_statements.items():
        total += statements
        covered += statements if merged_hits[block] > 0 else 0

    if total <= 0:
        print("coverage: profile is empty or covers no statements", file=sys.stderr)
        return 1

    exact = 100.0 * covered / total
    print(f"coverage {exact:.4f}% statements over {total} (threshold {threshold:g}%)")
    if exact < threshold:
        print(f"coverage below threshold: {exact:.4f}% < {threshold:g}%", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
