#!/usr/bin/env bash
# Scan for likely secrets. Prefer gitleaks; never print secret values.
# Block committed .env and other secret-bearing local config; allow
# committed examples such as .env.example.
set -euo pipefail

REPO_ROOT="${1:-.}"
if [[ ! -d "$REPO_ROOT" ]]; then
  echo "error: REPO_ROOT is not a directory: $REPO_ROOT" >&2
  exit 2
fi

cd "$REPO_ROOT"
echo "== Secrets check in $(pwd) =="

if command -v gitleaks >/dev/null 2>&1; then
  echo "Using gitleaks..."
  # redact / no-banner; exit non-zero on findings
  if gitleaks detect --source . --no-banner --redact; then
    echo "RESULT: gitleaks found no secrets."
    exit 0
  else
    echo "RESULT: gitleaks reported findings (values redacted). Remediatiate before push."
    exit 1
  fi
fi

echo "WARN: gitleaks not installed; running basic pattern scan (filenames + low-signal heuristics)."
echo "      Install: https://github.com/gitleaks/gitleaks — prefer that for real audits."

findings=0
is_env_example() {
  local base
  base=$(basename "$1")
  case "$base" in
    .env.example|.env.sample|.env.template|*.env.example) return 0 ;;
  esac
  return 1
}

# Suspicious filenames (do not open/print contents)
while IFS= read -r -d '' path; do
  if is_env_example "$path"; then
    continue
  fi
  echo "SUSPICIOUS FILE: $path"
  findings=$((findings + 1))
done < <(find . -type f \( \
  -name '*.pem' -o -name '*.p12' -o -name '*.pfx' -o \
  -name 'id_rsa' -o -name 'id_dsa' -o -name 'id_ecdsa' -o -name 'id_ed25519' -o \
  -name '*.key' -o -name 'credentials.json' -o -name 'service-account*.json' -o \
  -name '.env' -o -name '.env.*' \
  \) ! -path './.git/*' -print0 2>/dev/null)

# Content heuristics: report file path + pattern name only (never the match)
# Skip .git and common vendor dirs
scan_paths=$(find . -type f \
  ! -path './.git/*' \
  ! -path './node_modules/*' \
  ! -path './target/*' \
  ! -path './vendor/*' \
  ! -path './.venv/*' \
  ! -path './dist/*' \
  ! -path './build/*' \
  \( -name '*.env*' -o -name '*.yml' -o -name '*.yaml' -o -name '*.json' -o \
     -name '*.toml' -o -name '*.py' -o -name '*.ts' -o -name '*.js' -o \
     -name '*.go' -o -name '*.rs' -o -name '*.sh' -o -name '*.tf' -o \
     -name '*.md' -o -name 'Dockerfile*' \) 2>/dev/null | head -n 2000)

check_pattern() {
  local label="$1"
  local regex="$2"
  local file
  for file in $scan_paths; do
    if grep -EIq "$regex" "$file" 2>/dev/null; then
      echo "POSSIBLE SECRET ($label): $file"
      findings=$((findings + 1))
    fi
  done
}

check_pattern "AWS_ACCESS_KEY_ID" 'AKIA[0-9A-Z]{16}'
check_pattern "GitHub_PAT_shape" 'ghp_[A-Za-z0-9]{20,}'
check_pattern "Slack_token_shape" 'xox[baprs]-[A-Za-z0-9-]{10,}'
check_pattern "Private_key_header" '-----BEGIN (RSA |OPENSSH |EC )?PRIVATE KEY-----'

echo
if [[ "$findings" -gt 0 ]]; then
  echo "RESULT: $findings possible issue(s). Review paths above; rotate credentials if confirmed."
  echo "        Values were not printed. Install gitleaks for a thorough scan."
  exit 1
fi
echo "RESULT: basic scan found no obvious secret patterns (still install gitleaks for CI)."
exit 0
