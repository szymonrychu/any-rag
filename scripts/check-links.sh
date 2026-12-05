#!/usr/bin/env bash
# Fails when a relative Markdown link in README.md or docs/ points at a file or
# directory that does not exist, or at a #anchor with no matching heading in the
# target file (GitHub-style slugs, including same-file #anchor links). Handles
# links with a title and links in angle brackets; absolute /path links are
# rejected. External (scheme:) links are not fetched, so no network is needed.
# Fails when no Markdown file or no link is found, so it never passes empty.
# Usage: scripts/check-links.sh [root]   (default: the repository root)
set -euo pipefail
cd "${1:-$(dirname "$0")/..}"

# slugs FILE: GitHub-style heading slugs of FILE (fenced code skipped), one per
# line; repeated headings get -1, -2 suffixes.
slugs() {
  awk '
    /^(```|~~~)/ { fence = !fence; next }
    fence { next }
    /^#+[ \t]/ {
      s = $0
      sub(/^#+[ \t]+/, "", s)
      sub(/[ \t]+#+[ \t]*$/, "", s)
      gsub(/`/, "", s)
      while (match(s, /\[[^]]*\]\([^)]*\)/)) {
        t = substr(s, RSTART, RLENGTH); sub(/\]\(.*/, "", t); sub(/^\[/, "", t)
        s = substr(s, 1, RSTART - 1) t substr(s, RSTART + RLENGTH)
      }
      s = tolower(s)
      # Drop ASCII punctuation only: GitHub keeps non-ASCII letters. tolower()
      # lowercases them only in gawk; mawk leaves non-ASCII capitals as is, so
      # the anchor comparison below is case-insensitive to make up for it.
      gsub(/[!-,.\/:-@[-^`{-~]/, "", s)
      gsub(/ /, "-", s)
      n = seen[s]++
      print (n ? s "-" n : s)
    }' "$1"
}

bad=0
files=0
links=0
while IFS= read -r md; do
  files=$((files + 1))
  dir=$(dirname "$md")
  while IFS= read -r raw; do
    links=$((links + 1))
    target=${raw#\](}
    target=${target%)}
    case "$target" in
      \<*) target=${target#<}; target=${target%%>*} ;;
      *) target=${target%% *} ;;
    esac
    case "$target" in *:* | //*) continue ;; esac
    path=${target%%#*}
    anchor=""
    case "$target" in *'#'*) anchor=${target#*#} ;; esac
    case "$path" in
      /*) echo "$md: absolute link not allowed: $target" >&2; bad=1; continue ;;
      '') file=$md ;;
      *) file="$dir/$path" ;;
    esac
    if [ ! -e "$file" ]; then
      echo "$md: broken link: $target" >&2
      bad=1
      continue
    fi
    if [ -n "$anchor" ]; then
      if [ -d "$file" ] || [ "${file##*.}" != md ]; then
        echo "$md: anchor on a non-Markdown target: $target" >&2
        bad=1
      elif ! slugs "$file" | LC_ALL=C.UTF-8 grep -qixF -- "$anchor"; then
        echo "$md: broken anchor: $target" >&2
        bad=1
      fi
    fi
  done < <(grep -oE '\]\((<[^>]+>|[^) ]+)([ ]+"[^"]*")?\)' "$md" | sed -E 's/([ ]+"[^"]*")\)$/)/')
done < <(find README.md docs -name '*.md' 2>/dev/null | sort)

if [ "$files" -eq 0 ] || [ "$links" -eq 0 ]; then
  echo "check-links: found $files Markdown files and $links links; nothing checked" >&2
  exit 1
fi
[ "$bad" -eq 0 ] && echo "check-links: $links links in $files files ok" >&2
exit "$bad"
