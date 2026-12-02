# bench-compare.sh on a Linux server, 2026-12-02

Intel Core i7-4790 (4 cores, 8 threads), Ubuntu, kernel 6.8; Redis 8.4.8 in Docker.
Server on CPUs 0,1,4,5 and load tool on 2,3,6,7. Other services on the machine
used about 1.7 cores. `old` is master at 9c6ea4c, `new` adds pipeline lock
batching (00ec8c4, later reverted). Thousands of ops/s: median, ratio to `old`,
then the three runs.

```
BENCH_SSH=... BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 SERVER_CPUS=0,1,4,5 \
  CLIENT_CPUS=2,3,6,7 REPS=3 scripts/bench-compare.sh old=master new=WORKTREE redis
```

```
cell               test  | old                        | new                        | redis                     
P1 c50             get   |   254 1.00x (228/254/266)  |   246 0.97x (234/246/259)  |   194 0.77x (188/194/196) 
P1 c50             set   |   240 1.00x (228/240/242)  |   240 1.00x (233/240/241)  |   185 0.77x (169/185/187) 
P16 c50            get   |  1228 1.00x (1208/1228/1247) |  1168 0.95x (1167/1168/1209) |  1114 0.91x (1103/1114/1125)
P16 c50            set   |   988 1.00x (988/988/1000) |   961 0.97x (914/961/968)  |   900 0.91x (900/900/939) 
P16 c500           get   |  1181 1.00x (1169/1181/1186) |  1117 0.95x (1087/1117/1133) |   953 0.81x (952/953/971) 
P16 c500           set   |   964 1.00x (957/964/974)  |   906 0.94x (898/906/938)  |   846 0.88x (819/846/846) 
P16 c50 spread     hset  |   819 1.00x (809/819/829)  |   798 0.97x (797/798/812)  |   829 1.01x (808/829/834) 
P16 c50 spread     sadd  |   824 1.00x (816/824/829)  |   792 0.96x (784/792/792)  |   736 0.89x (717/736/737) 
P16 c50 spread     zadd  |   510 1.00x (502/510/520)  |   474 0.93x (471/474/482)  |   558 1.09x (531/558/564) 
P16 c50 one key    sadd  |   753 1.00x (734/753/755)  |   545 0.72x (545/545/565)  |   819 1.09x (808/819/848) 
P16 c50 one key    zadd  |   157 1.00x (156/157/158)  |   166 1.06x (165/166/168)  |   260 1.65x (260/260/262) 
P1 c50 one key     zadd  |   151 1.00x (148/151/158)  |   155 1.03x (153/155/155)  |   130 0.86x (129/130/131) 
```
