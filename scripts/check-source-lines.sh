#!/usr/bin/env bash
# Fail when source files exceed the non-blank line cap.
# Classification principles are in the skill; defaults plus optional
# .repo-bootstrap-limits let each repository's agent adjust paths.
set -euo pipefail

REPO_ROOT="${1:-.}"
if [[ $# -gt 0 ]]; then shift; fi
SCOPE=all
while [[ $# -gt 0 ]]; do
  case "$1" in
    --changed) SCOPE=changed; shift ;;
    --all) SCOPE=all; shift ;;
    *) echo "usage: check-source-lines.sh [REPO_ROOT] [--all|--changed]" >&2; exit 2 ;;
  esac
done
if [[ -n "${REPO_BOOTSTRAP_LINE_SCOPE:-}" ]]; then
  SCOPE="$REPO_BOOTSTRAP_LINE_SCOPE"
fi
case "$SCOPE" in all|changed) ;; *) echo "error: invalid scope: $SCOPE" >&2; exit 2 ;; esac

SOFT_IMPL=400
HARD_IMPL=800
SOFT_TEST=800
HARD_TEST=1500

if [[ ! -d "$REPO_ROOT" ]]; then
  echo "error: REPO_ROOT is not a directory: $REPO_ROOT" >&2
  exit 2
fi
cd "$REPO_ROOT"
echo "== Source line check in $(pwd) (scope=$SCOPE; impl soft $SOFT_IMPL / hard $HARD_IMPL; test soft $SOFT_TEST / hard $HARD_TEST) =="

CONFIG=".repo-bootstrap-limits"
EXCLUDE_PATS=()
SOURCE_PATS=()
TEST_PATS=()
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

in_list() {
  local path="$1"
  shift
  local pat
  for pat in "$@"; do
    if path_matches "$path" "$pat"; then
      return 0
    fi
  done
  return 1
}

if [[ -f "$CONFIG" ]]; then
  echo "NOTE: reading $CONFIG"
  while IFS= read -r line || [[ -n "$line" ]]; do
    case "$line" in
      ''|'#'*) continue ;;
    esac
    key=${line%%=*}
    val=${line#*=}
    cmd=${line%% *}
    rest=${line#* }
    case "$line" in
      soft_impl=*|hard_impl=*|soft_test=*|hard_test=*)
        case "$key" in
          soft_impl) SOFT_IMPL="$val" ;;
          hard_impl) HARD_IMPL="$val" ;;
          soft_test) SOFT_TEST="$val" ;;
          hard_test) HARD_TEST="$val" ;;
        esac
        ;;
      exclude\ *|source\ *|test\ *|exception\ *)
        case "$cmd" in
          exclude) EXCLUDE_PATS+=("$rest") ;;
          source) SOURCE_PATS+=("$rest") ;;
          test) TEST_PATS+=("$rest") ;;
          exception) EXCEPTION_PATS+=("$rest") ;;
        esac
        ;;
      warn_bytes=*|fail_bytes=*|size-exception\ *)
        # size thresholds belong to check-repo-size.sh
        continue
        ;;
      *)
        echo "WARN: ignoring unrecognized $CONFIG line: $line"
        ;;
    esac
  done < "$CONFIG"
fi

is_skipped_dir() {
  local path="$1"
  case "$path" in
    .git|/*/.git/*|.repo-bootstrap-backup/*|vendor/*|node_modules/*|*/node_modules/*|dist/*|*/dist/*|build/*|*/build/*|target/*|*/target/*|.venv/*|*/.venv/*)
      return 0 ;;
  esac
  return 1
}

is_default_excluded() {
  local path="$1"
  local base
  base=$(basename "$path")
  case "$base" in
    *.md|*.mdx|*.markdown|*.rst|*.adoc) return 0 ;;
    go.mod|go.sum|go.work|go.work.sum) return 0 ;;
    package.json|package-lock.json|yarn.lock|pnpm-lock.yaml|pnpm-lock.yml|bun.lock|bun.lockb|npm-shrinkwrap.json) return 0 ;;
    Cargo.toml|Cargo.lock) return 0 ;;
    pyproject.toml|poetry.lock|Pipfile|Pipfile.lock|constraints.txt|setup.cfg|uv.lock|pdm.lock) return 0 ;;
    requirements.txt|requirements-*.txt) return 0 ;;
    tsconfig.json|tsconfig.*.json|jsconfig.json) return 0 ;;
    *.yml|*.yaml|*.toml|*.ini|*.cfg|*.conf|*.properties) return 0 ;;
    .env.example|.env.sample|.env.template|*.env.example) return 0 ;;
    .gitignore|.gitattributes|.editorconfig|.dockerignore|.npmrc|.nvmrc) return 0 ;;
    LICENSE|LICENSE.*|NOTICE|CODEOWNERS|catalog.yaml|catalog.yml) return 0 ;;
    *.lock|*.lockb) return 0 ;;
    *.pb.go|*.gen.go|*.gen.ts|*.generated.go|*.generated.ts|*.min.js|*.min.css) return 0 ;;
  esac
  case "$base" in
    requirements*.txt) return 0 ;;
    tsconfig*.json) return 0 ;;
    eslint.config.*|prettier.config.*|.eslintrc*|.prettierrc*) return 0 ;;
  esac
  return 1
}

is_default_source() {
  local path="$1"
  local base
  base=$(basename "$path")
  case "$base" in
    *.go|*.rs|*.ts|*.tsx|*.js|*.jsx|*.mjs|*.cjs|*.py|*.pyi|*.c|*.h|*.cpp|*.cc|*.cxx|*.hpp|*.java|*.kt|*.kts|*.swift|*.cs|*.rb|*.php|*.scala|*.lua|*.sh|*.bash|*.zsh|*.vue|*.svelte|*.astro)
      return 0 ;;
  esac
  return 1
}

is_default_test() {
  local path="$1"
  local base
  base=$(basename "$path")
  case "$base" in
    *_test.go|*_test.rs|*.test.ts|*.test.tsx|*.test.js|*.test.jsx|*.spec.ts|*.spec.tsx|*.spec.js|*.spec.jsx|test_*.py|*_test.py|*_spec.rb|*_test.rb)
      return 0 ;;
  esac
  case "$path" in
    tests/*|*/tests/*|test/*|*/test/*|__tests__/*|*/__tests__/*|spec/*|*/spec/*)
      return 0 ;;
  esac
  return 1
}

list_files() {
  if [[ "$SCOPE" == changed ]]; then
    local base_ref="${REPO_BOOTSTRAP_LINE_BASE:-}"
    if [[ -z "$base_ref" ]]; then
      if git rev-parse --verify --quiet origin/main >/dev/null; then
        base_ref=origin/main
      elif git rev-parse --verify --quiet main >/dev/null; then
        base_ref=main
      else
        echo "error: --changed requires REPO_BOOTSTRAP_LINE_BASE or origin/main / main" >&2
        exit 2
      fi
    fi
    git diff --name-only --diff-filter=ACMR -z "$base_ref"...HEAD
  elif git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    git ls-files -z
  else
    echo "error: not a git work tree; pass a git repository" >&2
    exit 2
  fi
}

warns=0
fails=0
checked=0
while IFS= read -r -d '' file; do
  [[ -f "$file" && ! -L "$file" ]] || continue
  if is_skipped_dir "$file"; then
    continue
  fi
  if in_list "$file" "${EXCEPTION_PATS[@]+"${EXCEPTION_PATS[@]}"}"; then
    echo "EXCEPTION (line cap skipped): $file"
    continue
  fi
  if in_list "$file" "${EXCLUDE_PATS[@]+"${EXCLUDE_PATS[@]}"}"; then
    continue
  fi
  treat_source=0
  treat_test=0
  if in_list "$file" "${SOURCE_PATS[@]+"${SOURCE_PATS[@]}"}"; then
    treat_source=1
  fi
  if in_list "$file" "${TEST_PATS[@]+"${TEST_PATS[@]}"}"; then
    treat_test=1
    treat_source=1
  fi
  if [[ "$treat_source" -eq 0 ]]; then
    if is_default_excluded "$file"; then
      continue
    fi
    if is_default_source "$file"; then
      treat_source=1
    else
      continue
    fi
  fi
  if [[ "$treat_test" -eq 0 ]] && is_default_test "$file"; then
    treat_test=1
  fi

  # -I skips binary files (GNU and BSD grep)
  lines=$(grep -Ice '[^[:space:]]' "$file" 2>/dev/null || true)
  if [[ -z "$lines" ]]; then
    continue
  fi
  checked=$((checked + 1))
  if [[ "$treat_test" -eq 1 ]]; then
    soft=$SOFT_TEST
    hard=$HARD_TEST
    kind=test
  else
    soft=$SOFT_IMPL
    hard=$HARD_IMPL
    kind=impl
  fi
  if [[ "$lines" -gt "$hard" ]]; then
    echo "FAIL: $lines non-blank lines ($kind hard $hard)  $file"
    fails=$((fails + 1))
  elif [[ "$lines" -gt "$soft" ]]; then
    echo "WARN: $lines non-blank lines ($kind soft $soft)  $file"
    warns=$((warns + 1))
  fi
done < <(list_files)

echo
echo "Checked $checked source file(s); $warns warning(s), $fails failure(s)."
if [[ "$fails" -gt 0 ]]; then
  echo "RESULT: source line hard cap exceeded. Split by use-case or responsibility, or record a documented exception in $CONFIG."
  exit 1
fi
echo "RESULT: no source file over the hard non-blank line cap."
exit 0
