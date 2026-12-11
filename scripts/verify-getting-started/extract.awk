# Prints one fenced code block from a Markdown file.
#
#   awk -v sec='^## 2[.]' -v lang=sh -v n=1 -f extract.awk page.md
#
# sec   regex for the "## " heading of the section to read (use [.] for a dot)
# lang  fence language ("sh", "text", ...), or "*" for any
# n     which matching block: 1 is the first; 0 prints all of them, each
#       followed by a line "@@FENCE@@"
# Fences may be indented (inside a list item); the indent is removed.
BEGIN { insec = 0; infence = 0; cnt = 0; cap = 0; indent = 0 }
{
  if (!infence && $0 ~ /^## /) { insec = ($0 ~ sec); cnt = 0; next }
  if ($0 ~ /^[ \t]*```/) {
    if (!infence) {
      infence = 1
      line = $0
      match(line, /^[ \t]*/)
      indent = RLENGTH
      fl = substr(line, indent + 4)
      sub(/[ \t]+$/, "", fl)
      cap = 0
      if (insec && (lang == "*" || fl == lang)) {
        cnt++
        if (n == 0 || cnt == n) cap = 1
      }
    } else {
      infence = 0
      if (cap) {
        if (n == 0) print "@@FENCE@@"
        else exit
      }
      cap = 0
    }
    next
  }
  if (infence && cap) {
    line = $0
    strip = 0
    while (strip < indent && substr(line, 1, 1) == " ") { line = substr(line, 2); strip++ }
    print line
  }
}
