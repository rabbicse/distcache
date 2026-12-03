# Combining writes on a busy shard, Linux server, 2026-12-03

Intel Core i7-4790 (4 cores, 8 threads), Ubuntu, kernel 6.8; Redis 8.4.8 in Docker.
Server on CPUs 0,1,4,5 and load tool on 2,3,6,7. The machine's load average
was 0.23 just before the run. Thousands of ops/s: median, ratio to the first
column, then the three runs. `docs/benchmarks.md` ("Combining writes on a busy
shard") explains them.

`master` is 84739f7; `combine` is the same code plus shard combining (8bca1ab).

```
BENCH_SSH=... BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 SERVER_CPUS=0,1,4,5 \
  CLIENT_CPUS=2,3,6,7 REPS=3 scripts/bench-compare.sh master=master combine=WORKTREE redis
```

```
cell               test  | master                     | combine                    | redis                     
P1 c50             get   |   277 1.00x (253/277/280)  |   270 0.98x (254/270/273)  |   199 0.72x (198/199/200) 
P1 c50             set   |   250 1.00x (244/250/251)  |   247 0.99x (245/247/249)  |   189 0.76x (186/189/192) 
P16 c50            get   |  1622 1.00x (1609/1622/1623) |  1584 0.98x (1581/1584/1604) |  1140 0.70x (1131/1140/1157)
P16 c50            set   |  1218 1.00x (1214/1218/1234) |  1210 0.99x (1196/1210/1212) |   964 0.79x (958/964/968) 
P16 c500           get   |  1516 1.00x (1478/1516/1557) |  1532 1.01x (1498/1532/1550) |  1060 0.70x (1012/1060/1060)
P16 c500           set   |  1244 1.00x (1235/1244/1245) |  1211 0.97x (1210/1211/1219) |   882 0.71x (866/882/900) 
P16 c50 spread     hset  |  1025 1.00x (1015/1025/1032) |  1002 0.98x (992/1002/1019) |   869 0.85x (850/869/873) 
P16 c50 spread     sadd  |   967 1.00x (959/967/992)  |   950 0.98x (945/950/952)  |   765 0.79x (753/765/768) 
P16 c50 spread     zadd  |   750 1.00x (724/750/797)  |   769 1.03x (759/769/777)  |   584 0.78x (575/584/594) 
P16 c50 one key    sadd  |   840 1.00x (831/840/866)  |   838 1.00x (832/838/850)  |   866 1.03x (862/866/871) 
P16 c50 one key    zadd  |   338 1.00x (337/338/341)  |   419 1.24x (409/419/421)  |   284 0.84x (284/284/287) 
P1 c50 one key     zadd  |   207 1.00x (207/207/208)  |   236 1.14x (234/236/240)  |   135 0.65x (134/135/138) 
```
