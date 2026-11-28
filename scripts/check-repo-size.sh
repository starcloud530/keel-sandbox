#!/usr/bin/env bash
# Warn when a tracked file exceeds 1 MiB; fail over 5 MiB.
# Optional .repo-bootstrap-limits may override thresholds or list size exceptions.
set -euo pipefail

REPO_ROOT="${1:-.}"
WARN_BYTES=$((1024 * 1024))
FAIL_BYTES=$((5 * 1024 * 1024))
if [[ ! -d "$REPO_ROOT" ]]; then
  echo "error: REPO_ROOT is not a directory: $REPO_ROOT" >&2
  exit 2
fi

cd "$REPO_ROOT"
CONFIG=".repo-bootstrap-limits"
EXCEPTION_PATS=()

path_matches() {
  local path="$1"
  local pat="$2"
  local base
  base=$(basename "$path")
  case "$path" in
    $pat) return 0 ;;
  esac
  case "$base" in
    $pat) return 0 ;;
  esac
  case "$path" in
    $pat/*) return 0 ;;
  esac
  return 1
}

if [[ -f "$CONFIG" ]]; then
  echo "NOTE: reading $CONFIG"
  while IFS= read -r line || [[ -n "$line" ]]; do
    case "$line" in
      ''|'#'*) continue ;;
      warn_bytes=*) WARN_BYTES=${line#warn_bytes=} ;;
      fail_bytes=*) FAIL_BYTES=${line#fail_bytes=} ;;
      size-exception\ *) EXCEPTION_PATS+=("${line#size-exception }") ;;
    esac
  done < "$CONFIG"
fi

echo "== Repo size check in $(pwd) (warn > $WARN_BYTES bytes / fail > $FAIL_BYTES bytes) =="

warns=0
fails=0

scan_file() {
  local file="$1"
  local size mb
  local pat
  if [[ ! -f "$file" || -L "$file" ]]; then
    return 0
  fi
  for pat in "${EXCEPTION_PATS[@]+"${EXCEPTION_PATS[@]}"}"; do
    if path_matches "$file" "$pat"; then
      echo "EXCEPTION (size cap skipped): $file"
      return 0
    fi
  done
  size=$(wc -c <"$file" | tr -d ' ')
  mb=$(awk -v s="$size" 'BEGIN { printf "%.2f", s/1024/1024 }')
  if [[ "$size" -gt "$FAIL_BYTES" ]]; then
    echo "FAIL: ${mb}MB  $file"
    fails=$((fails + 1))
  elif [[ "$size" -gt "$WARN_BYTES" ]]; then
    echo "WARN: ${mb}MB  $file"
    warns=$((warns + 1))
  fi
}

if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  while IFS= read -r -d '' file; do
    scan_file "$file"
  done < <(git ls-files -z)
else
  echo "NOTE: not a git work tree; scanning filesystem (excluding .git/node_modules/target)."
  while IFS= read -r -d '' file; do
    scan_file "${file#./}"
  done < <(find . -type f \
    ! -path './.git/*' \
    ! -path './node_modules/*' \
    ! -path './target/*' \
    ! -path './.venv/*' \
    ! -path './vendor/*' \
    -print0)
fi

if command -v git-sizer >/dev/null 2>&1; then
  echo
  echo "-- git-sizer summary --"
  git-sizer --verbose || true
else
  echo
  echo "TIP: install git-sizer for deeper history/blob analysis:"
  echo "     https://github.com/github/git-sizer"
fi

echo
if command -v du >/dev/null 2>&1; then
  echo "Approximate sizes:"
  du -sh . 2>/dev/null || true
  [[ -d .git ]] && du -sh .git 2>/dev/null || true
fi

echo
if [[ "$fails" -gt 0 ]]; then
  echo "RESULT: $fails file(s) over the 5MB hard cap, $warns file(s) over the 1MB warning. Use Git LFS, external artifacts, or a documented size-exception in $CONFIG."
  exit 1
fi
if [[ "$warns" -gt 0 ]]; then
  echo "RESULT: no file over the 5MB hard cap; $warns file(s) over the 1MB warning."
  exit 0
fi
echo "RESULT: no tracked/scanned files over the 1MB warning threshold."
exit 0
