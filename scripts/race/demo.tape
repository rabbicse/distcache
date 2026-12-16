# VHS tape for the "time to finish" video: types each race and waits for
# its result line. See scripts/race/README.md for how to run it with the
# charmbracelet/vhs image. Run from the repository root.

Output race.mp4

Set Shell "bash"
Set Width 1920
Set Height 1080
Set FontSize 22
Set Padding 32
Set TypingSpeed 45ms
Set Theme "Dracula"

Hide
Type "export PS1='$ ' && clear"
Enter
Show

Type "# The same job on the same CPUs: Redis 8.4 first, then DistCache."
Sleep 800ms
Enter
Type "scripts/race/race.sh single"
Sleep 500ms
Enter
Wait+Screen@20m /\(\d+\.\d+x\)/
Sleep 5s

Type "clear && scripts/race/race.sh iothreads"
Sleep 500ms
Enter
Wait+Screen@20m /\(\d+\.\d+x\)/
Sleep 5s

Type "clear && scripts/race/race.sh replication"
Sleep 500ms
Enter
Wait+Screen@20m /\(\d+\.\d+x\)/
Sleep 5s

Type "clear && scripts/race/race.sh cluster"
Sleep 500ms
Enter
Wait+Screen@20m /\(\d+\.\d+x\)/
Sleep 6s
