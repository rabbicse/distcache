# Replica fan-out phase 1 results, Linux server, 2026-12-04 to 2026-12-07

Intel Core i7-4790 (4 cores, 8 threads), Ubuntu, kernel 6.8; Redis 8.4.8 in
Docker. Servers pinned to CPUs 0,1,4,5 and load tools to 2,3,6,7.
`docs/benchmarks.md` ("Replica fan-out phase 1") explains the runs. "Old" is
4633442 (before any fan-out change), "new" is bbf6b8e (phase 1), and the WAIT
rerun uses f384a11 (bbf6b8e plus the WAIT fix). Every binary was built from a
clean checkout. Containers of other projects were running on the host.

## Same commands as before, old against new (`scripts/bench-compare.sh`, REPS=5)

Thousands of operations per second: median, ratio to old, then the five runs.

AOF off:

```
cell               test  | old                        | new                        | redis                     
P1 c50             get   |   227 1.00x (220/221/227/228/230) |   226 0.99x (220/224/226/226/230) |   135 0.60x (135/135/135/135/135)
P1 c50             set   |   209 1.00x (208/209/209/210/212) |   213 1.02x (205/207/213/213/217) |   132 0.63x (130/131/132/132/132)
P16 c50            get   |  1552 1.00x (1490/1515/1552/1561/1563) |  1545 1.00x (1517/1538/1545/1557/1557) |   989 0.64x (980/982/989/997/1000)
P16 c50            set   |  1289 1.00x (1238/1270/1289/1292/1294) |  1294 1.00x (1267/1284/1294/1304/1311) |   859 0.67x (854/859/859/859/865)
P16 c500           get   |  1561 1.00x (1555/1560/1561/1590/1606) |  1554 1.00x (1508/1515/1554/1573/1607) |   921 0.59x (868/879/921/933/947)
P16 c500           set   |  1314 1.00x (1292/1304/1314/1323/1340) |  1322 1.01x (1275/1297/1322/1342/1349) |   791 0.60x (774/783/791/804/806)
P16 c50 spread     hset  |  1079 1.00x (1033/1075/1079/1103/1108) |  1078 1.00x (1072/1074/1078/1078/1097) |   781 0.72x (769/777/781/785/786)
P16 c50 spread     sadd  |  1038 1.00x (983/1024/1038/1050/1057) |  1030 0.99x (1011/1021/1030/1049/1050) |   701 0.68x (695/698/701/703/704)
P16 c50 spread     zadd  |   830 1.00x (824/825/830/857/861) |   846 1.02x (820/831/846/869/876) |   550 0.66x (543/548/550/558/558)
P16 c50 one key    sadd  |   856 1.00x (840/850/856/866/889) |   858 1.00x (849/851/858/892/894) |   782 0.91x (779/781/782/783/790)
P16 c50 one key    zadd  |   446 1.00x (431/437/446/458/460) |   449 1.01x (432/447/449/453/456) |   278 0.62x (277/277/278/280/281)
P1 c50 one key     zadd  |   214 1.00x (209/210/214/214/217) |   217 1.01x (213/215/217/217/217) |   106 0.50x (104/105/106/107/107)
```

`appendonly yes`, `appendfsync everysec`:

```
cell               test  | old                        | new                        | redis                     
P1 c50             get   |   230 1.00x (223/227/230/231/231) |   226 0.98x (223/226/226/227/227) |   136 0.59x (133/135/136/136/137)
P1 c50             set   |   190 1.00x (188/189/190/192/194) |   205 1.08x (196/201/205/206/206) |   123 0.64x (122/122/123/124/124)
P16 c50            get   |  1560 1.00x (1535/1545/1560/1564/1576) |  1546 0.99x (1487/1518/1546/1558/1570) |   987 0.63x (984/987/987/993/994)
P16 c50            set   |   864 1.00x (848/852/864/867/882) |  1083 1.25x (1056/1061/1083/1087/1093) |   645 0.75x (635/641/645/650/652)
P16 c500           get   |  1540 1.00x (1492/1514/1540/1542/1562) |  1561 1.01x (1519/1552/1561/1563/1568) |   881 0.57x (863/877/881/917/928)
P16 c500           set   |   947 1.00x (917/928/947/951/969) |  1131 1.19x (1101/1120/1131/1136/1164) |   602 0.64x (598/599/602/607/608)
P16 c50 spread     hset  |   672 1.00x (668/669/672/673/675) |   899 1.34x (875/895/899/918/930) |   570 0.85x (564/568/570/571/571)
P16 c50 spread     sadd  |   768 1.00x (725/754/768/772/781) |   887 1.15x (871/882/887/895/916) |   542 0.71x (538/539/542/542/543)
P16 c50 spread     zadd  |   578 1.00x (543/572/578/598/599) |   737 1.27x (724/727/737/764/769) |   424 0.73x (419/423/424/430/433)
P16 c50 one key    sadd  |   758 1.00x (722/751/758/760/765) |   801 1.06x (786/795/801/801/817) |   691 0.91x (690/690/691/692/693)
P16 c50 one key    zadd  |   366 1.00x (361/361/366/369/369) |   408 1.12x (400/403/408/409/409) |   232 0.63x (230/232/232/234/237)
P1 c50 one key     zadd  |   178 1.00x (171/177/178/178/179) |   196 1.10x (186/195/196/196/200) |    96 0.54x (96/96/96/97/99)
```

## Propagation microbenchmark (host, 5 runs each)

`go test -run ^$ -bench PropagateReplicas -count 5 ./src/internal/server` at bbf6b8e:

```
BenchmarkPropagateReplicas/0-4  	 6580866	       171.9 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/0-4  	 6640399	       177.1 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/0-4  	 6745845	       169.8 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/0-4  	 7076430	       171.4 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/0-4  	 7317274	       171.3 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/1-4  	 5438852	       210.7 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/1-4  	 5633938	       209.9 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/1-4  	 5812242	       204.1 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/1-4  	 5820243	       204.7 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/1-4  	 5846563	       211.0 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/2-4  	 4346090	       270.6 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/2-4  	 4357195	       254.1 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/2-4  	 4434289	       272.3 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/2-4  	 4515576	       245.0 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/2-4  	 4550836	       267.8 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/4-4  	 4042083	       288.7 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/4-4  	 4083272	       288.2 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/4-4  	 4120143	       278.1 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/4-4  	 4146469	       293.2 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/4-4  	 4256804	       300.2 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/8-4  	 3793324	       336.2 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/8-4  	 3816226	       324.2 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/8-4  	 3849432	       329.7 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/8-4  	 3851835	       326.7 ns/op	      37 B/op	       0 allocs/op
BenchmarkPropagateReplicas/8-4  	 3897960	       308.6 ns/op	      37 B/op	       0 allocs/op
```

## Master with replicas, `scripts/bench-cluster.sh` at bbf6b8e (REPS=3)

`SETUPS=replicas` (real replicas) and `SETUPS=replicas REPLICA_MODE=null`;
n is nodes (n=3 is a master and 2 replicas). Median, p99 in ms, three runs.

```
replicas       n=1 distcache GET all nodes P16    med=   1204819 p99=2.023  runs=1222494/1149425/1204819
replicas       n=1 redis     GET all nodes P16    med=   1066098 p99=1.255  runs=1040222/1066098/1114413
replicas       n=1 distcache SET P1               med=    159936 p99=0.639  runs=177699/159936/133289
replicas       n=1 redis     SET P1               med=    133333 p99=0.479  runs=133333/133289/145402
replicas       n=1 distcache SET P16              med=    999500 p99=3.239  runs=999500/999500/999500
replicas       n=1 redis     SET P16              med=    888099 p99=1.223  runs=888099/888494/888099
replicas       n=3 distcache GET all nodes P16    med=   1387487 p99=12.239  runs=1360777/1400468/1387487
replicas       n=3 redis     GET all nodes P16    med=   2147749 p99=1.655  runs=2163520/2100768/2147749
replicas       n=3 distcache SET P1               med=    114220 p99=1.791  runs=114220/114253/114220
replicas       n=3 redis     SET P1               med=    114253 p99=0.623  runs=114123/114253/114253
replicas       n=3 distcache SET P16              med=    470478 p99=10.687  runs=470367/499750/470478
replicas       n=3 redis     SET P16              med=    614817 p99=2.103  runs=614817/614817/614817
replicas       n=3 distcache catch-up ms          med=      2293 p99=None  runs=2293/2608/2284
replicas       n=3 redis     catch-up ms          med=         6 p99=None  runs=6/6/6
replicas       n=5 distcache GET all nodes P16    med=   1316077 p99=25.871  runs=1318814/1293362/1316077
replicas       n=5 redis     GET all nodes P16    med=   2422178 p99=4.895  runs=2422178/2459627/2389920
replicas       n=5 distcache SET P1               med=     94096 p99=3.455  runs=94096/94073/94096
replicas       n=5 redis     SET P1               med=    106638 p99=0.719  runs=106610/106638/106638
replicas       n=5 distcache SET P16              med=    204981 p99=25.647  runs=204981/199780/242277
replicas       n=5 redis     SET P16              med=    420610 p99=3.167  runs=420256/420610/420610
replicas       n=5 distcache catch-up ms          med=       566 p99=None  runs=566/339/2040
replicas       n=5 redis     catch-up ms          med=        12 p99=None  runs=12/12/12
replicas-null  n=1 distcache SET P1               med=    177699 p99=0.599  runs=177699/159936/177699
replicas-null  n=1 redis     SET P1               med=    133289 p99=0.479  runs=133289/133289/133333
replicas-null  n=1 distcache SET P16              med=   1000000 p99=3.423  runs=1000000/1000000/999500
replicas-null  n=1 redis     SET P16              med=    888494 p99=1.215  runs=888494/888494/888099
replicas-null  n=5 distcache SET P1               med=    114253 p99=0.775  runs=123001/114253/114253
replicas-null  n=5 redis     SET P1               med=    114220 p99=0.495  runs=114220/114253/106610
replicas-null  n=5 distcache SET P16              med=    799680 p99=4.303  runs=799680/799680/799680
replicas-null  n=5 redis     SET P16              med=    666001 p99=1.655  runs=666001/666222/614817
```

## Null replicas, long bursts (n=10,000,000)

`redis-benchmark -t set -n 10000000 -r 100000 -c 50 -P 16 --threads 2` against
the master, with 0, 1 or 4 null replicas from `distcache-bench --null-replica`.
Columns: replicas, round, rps, p99 ms, master CPU microseconds during the run,
master CPU microseconds per SET.

```
0,1,1080964,3.287,35952493,3.595
1,1,930146,3.847,41836370,4.184
4,1,850919,4.415,45350367,4.535
0,2,1080964,3.351,36258116,3.626
1,2,930146,4.087,41983981,4.198
4,2,869414,4.223,45289326,4.529
0,3,1080847,3.399,36028111,3.603
1,3,930060,3.943,41875129,4.188
4,3,850919,4.423,45692854,4.569
profiled: 850847,4.183
```

Mutex profile of the profiled 4-null-replica run (5 s, `runtime.SetMutexProfileFraction(5)`):
the propagator lock `p.mu` in `propagate` 30.5% of the wait time, shard
`RWMutex.Unlock` 69% (shard locks held while waiting for `p.mu`), stream wake
3%. CPU profile: `propagate` 7% cumulative, system calls 28%.

## Durability

`cd src/test/e2e && go test -run Crash -count=3` at bbf6b8e on the host:

```
--- PASS: TestCrashRecoveryEverysec (6.71s)
--- PASS: TestCrashKeepsEveryAcknowledgedWrite (4.90s)
--- PASS: TestCrashKeepsEveryAcknowledgedWriteWithReplicas (0.80s)
--- PASS: TestCrashRecoveryEverysec (6.67s)
--- PASS: TestCrashKeepsEveryAcknowledgedWrite (5.01s)
--- PASS: TestCrashKeepsEveryAcknowledgedWriteWithReplicas (0.82s)
--- PASS: TestCrashRecoveryEverysec (6.67s)
ok  	github.com/rabbicse/distcache/src/test/e2e	40.408s
rc=0
```

## One replica paused (T7), bbf6b8e

Master and 4 replicas, default `client-output-buffer-limit replica 256mb 64mb 60`;
200,000 1 KiB `SET`s to warm up, then replica 7105 gets `SIGSTOP` and the master
takes 1,500,000 1 KiB `SET`s (50 clients, pipeline 16). The master container's
`memory.current` is sampled every 0.5 s. The control run is the same without
`SIGSTOP`. First a single run, then two rounds of paused + control.

```
== T7 distcache
baseline master memory.current 255242240
"SET","155990.02","5.114","0.056","2.623","17.791","30.079","79.295"
burst seconds 10
after: connected_slaves=3 disconnections=1 seconds_since_stop=10
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 588529664 growth 333287424 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
## t7ctl round 1
== T7 distcache
baseline master memory.current 221614080
"SET","132978.72","5.895","0.072","3.575","19.551","32.463","93.759"
burst seconds 12
after: connected_slaves=3 disconnections=1 seconds_since_stop=12
replica 7102 offset 1817300065 master 1817300065 link up
replica 7103 offset 1817300065 master 1817300065 link up
replica 7104 offset 1817300065 master 1817300065 link up
peak master memory.current 649723904 growth 428109824 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
== T7 control (no SIGSTOP)
baseline master memory.current 236077056
"SET","109473.07","7.198","0.072","4.031","24.991","41.663","130.367"
burst seconds 14
after: connected_slaves=4 disconnections=0 seconds_since_stop=14
replica 7102 offset 1817300065 master 1817300065 link up
replica 7103 offset 1817300065 master 1817300065 link up
replica 7104 offset 1817300065 master 1817300065 link up
peak master memory.current 404516864 growth 168439808 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
## t7ctl round 2
== T7 distcache
baseline master memory.current 223907840
"SET","124223.60","6.286","0.072","3.967","20.191","33.471","92.287"
burst seconds 13
after: connected_slaves=3 disconnections=1 seconds_since_stop=13
replica 7102 offset 1817300065 master 1817300065 link up
replica 7103 offset 1817300065 master 1817300065 link up
replica 7104 offset 1817300065 master 1817300065 link up
peak master memory.current 677363712 growth 453455872 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
== T7 control (no SIGSTOP)
baseline master memory.current 238391296
"SET","115048.32","6.898","0.072","3.503","24.431","40.031","149.375"
burst seconds 14
after: connected_slaves=4 disconnections=0 seconds_since_stop=14
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 433553408 growth 195162112 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
```

## WAIT latency

`SET` then `WAIT 1 0` on one connection, 20,000 pairs (scratch tool `waitlat`).
Columns: kind, replicas, round, pairs, p50 µs, p99 µs, max µs, replies short of 1.
Before the fix (bbf6b8e):

```
wait,distcache,2,1,20000,6414,6759,10199,0
wait,distcache,4,1,20000,6654,7000,10279,0
wait,redis,2,1,20000,111,147,510,0
wait,redis,4,1,20000,136,203,3878,0
wait,distcache,2,2,20000,6421,6742,10208,0
wait,distcache,4,2,20000,5765,7298,12712,0
wait,redis,2,2,20000,115,178,3052,0
wait,redis,4,2,20000,141,190,3831,0
wait,distcache,2,3,20000,5517,6762,10851,0
wait,distcache,4,3,20000,5525,7213,12973,0
wait,redis,2,3,20000,121,200,4839,0
wait,redis,4,3,20000,147,602,6833,0
```

With the fix (f384a11), load average 10 to 15 from other containers on the host:

```
wait,distcache,2,1,20000,1271,2376,7452,0
wait,distcache,4,1,20000,304,1636,6356,0
wait,redis,2,1,20000,131,496,4645,0
wait,redis,4,1,20000,161,731,3765,0
wait,distcache,2,2,20000,1263,1734,7041,0
wait,distcache,4,2,20000,324,1673,4556,0
wait,redis,2,2,20000,124,541,3548,0
wait,redis,4,2,20000,132,182,4024,0
wait,distcache,2,3,20000,390,1514,5126,0
wait,distcache,4,3,20000,311,1567,4146,0
wait,redis,2,3,20000,181,2066,6065,0
wait,redis,4,3,20000,149,481,6863,0
```
