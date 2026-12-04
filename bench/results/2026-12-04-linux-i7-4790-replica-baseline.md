# Replica fan-out baseline, Linux server, 2026-12-04

Intel Core i7-4790 (4 cores, 8 threads), Ubuntu, kernel 6.8; Redis 8.4.8 in Docker.
`docs/benchmarks.md` ("Replica fan-out baseline") explains the runs. Every
run built DistCache from 4633442, the code before any fan-out change. Medians
of three rounds, then the three runs. Containers of other projects were
running on the host (load average about 2 to 3).

```
BENCH_SSH=... BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 REPS=3 SETUPS=replicas scripts/bench-cluster.sh
BENCH_SSH=... BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 REPS=3 SETUPS=replicas REPLICA_MODE=null scripts/bench-cluster.sh
BENCH_SSH=... BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 REPS=3 SETUPS=apply scripts/bench-cluster.sh
BENCH_SSH=... BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 REPS=3 SETUPS=replicas NODES=1 SERVER_CPUS=<0 | 0,1 | 0,1,4,5> scripts/bench-cluster.sh
```

## replicas-real

```
built distcache-server (4633442)
replicas  1      distcache      GET all nodes P16           1217532   runs 1139818/1217532/1224490
replicas  1      redis          GET all nodes P16           1093294   runs 1025290/1093294/1099707
replicas  1      distcache      SET P1                       159936   runs 159936/159936/159936
replicas  1      redis          SET P1                       145402   runs 133289/145402/145402
replicas  1      distcache      SET P16                      999500   runs 999500/999500/1000000
replicas  1      redis          SET P16                      888494   runs 799680/888494/888494
replicas  2      distcache      GET all nodes P16           1370165   runs 1357161/1370165/1389488
replicas  2      redis          GET all nodes P16           1566997   runs 1548791/1566997/1932076
replicas  2      distcache      SET P1                       114220   runs 114188/114220/114253
replicas  2      redis          SET P1                       123039   runs 114253/123039/123077
replicas  2      distcache      SET P16                      470367   runs 470256/470367/499625
replicas  2      redis          SET P16                      615006   runs 571102/615006/666001
replicas  2      distcache      catch-up ms                    1229   runs 1193/1229/1310
replicas  2      redis          catch-up ms                       3   runs 3/3/3
replicas  3      distcache      GET all nodes P16           1372872   runs 1356289/1372872/1395500
replicas  3      redis          GET all nodes P16           2129724   runs 2101425/2129724/2195151
replicas  3      distcache      SET P1                       106638   runs 99975/106638/106638
replicas  3      redis          SET P1                       114253   runs 114253/114253/114253
replicas  3      distcache      SET P16                      257898   runs 249844/257898/257898
replicas  3      redis          SET P16                      614817   runs 570939/614817/666222
replicas  3      distcache      catch-up ms                       6   runs 6/6/6
replicas  3      redis          catch-up ms                       6   runs 6/6/6
replicas  5      distcache      GET all nodes P16           1311700   runs 1301290/1311700/1329596
replicas  5      redis          GET all nodes P16           2418886   runs 2348107/2418886/2450720
replicas  5      distcache      SET P1                        84193   runs 84175/84193/84193
replicas  5      redis          SET P1                       106638   runs 106638/106638/106638
replicas  5      distcache      SET P16                      153692   runs 153692/153692/156678
replicas  5      redis          SET P16                      420521   runs 420345/420521/420521
replicas  5      distcache      catch-up ms                      12   runs 12/12/12
replicas  5      redis          catch-up ms                      12   runs 12/12/14

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,159936,0.151,0.679
replicas,1,distcache,SET P16,999500,0.519,3.359
replicas,1,distcache,GET all nodes P16,1224490,,2.039
replicas,1,redis,SET P1,145402,0.279,0.487
replicas,1,redis,SET P16,888494,0.863,1.183
replicas,1,redis,GET all nodes P16,1093294,,0.959
replicas,2,distcache,SET P1,114253,0.247,1.527
replicas,2,distcache,SET P16,470256,1.087,8.943
replicas,2,distcache,catch-up ms,1193,,
replicas,2,distcache,GET all nodes P16,1357161,,7.095
replicas,2,redis,SET P1,123077,0.327,0.575
replicas,2,redis,SET P16,571102,1.175,2.791
replicas,2,redis,catch-up ms,3,,
replicas,2,redis,GET all nodes P16,1548791,,1.591
replicas,3,distcache,SET P1,106638,0.271,2.223
replicas,3,distcache,SET P16,257898,1.927,17.071
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1356289,,12.639
replicas,3,redis,SET P1,114253,0.343,0.631
replicas,3,redis,SET P16,570939,1.183,2.151
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2129724,,1.647
replicas,5,distcache,SET P1,84175,0.327,4.055
replicas,5,distcache,SET P16,156678,3.455,25.583
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1329596,,26.703
replicas,5,redis,SET P1,106638,0.367,0.703
replicas,5,redis,SET P16,420521,1.711,3.167
replicas,5,redis,catch-up ms,14,,
replicas,5,redis,GET all nodes P16,2450720,,4.679
replicas,1,distcache,SET P1,159936,0.159,0.623
replicas,1,distcache,SET P16,999500,0.535,4.047
replicas,1,distcache,GET all nodes P16,1217532,,2.079
replicas,1,redis,SET P1,145402,0.279,0.479
replicas,1,redis,SET P16,888494,0.863,1.223
replicas,1,redis,GET all nodes P16,1099707,,0.943
replicas,2,distcache,SET P1,114188,0.247,1.191
replicas,2,distcache,SET P16,499625,1.031,9.079
replicas,2,distcache,catch-up ms,1310,,
replicas,2,distcache,GET all nodes P16,1370165,,7.039
replicas,2,redis,SET P1,123039,0.327,0.591
replicas,2,redis,SET P16,666001,1.119,2.023
replicas,2,redis,catch-up ms,3,,
replicas,2,redis,GET all nodes P16,1932076,,1.455
replicas,3,distcache,SET P1,106638,0.271,1.975
replicas,3,distcache,SET P16,249844,1.919,17.551
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1395500,,11.895
replicas,3,redis,SET P1,114253,0.335,0.607
replicas,3,redis,SET P16,614817,1.143,2.175
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2101425,,1.639
replicas,5,distcache,SET P1,84193,0.335,3.999
replicas,5,distcache,SET P16,153692,3.471,26.143
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1311700,,26.351
replicas,5,redis,SET P1,106638,0.375,0.719
replicas,5,redis,SET P16,420345,1.735,3.247
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2348107,,4.823
replicas,1,distcache,SET P1,159936,0.151,0.663
replicas,1,distcache,SET P16,1000000,0.519,3.327
replicas,1,distcache,GET all nodes P16,1139818,,2.047
replicas,1,redis,SET P1,133289,0.271,0.479
replicas,1,redis,SET P16,799680,0.879,1.175
replicas,1,redis,GET all nodes P16,1025290,,1.039
replicas,2,distcache,SET P1,114220,0.247,1.095
replicas,2,distcache,SET P16,470367,1.095,9.175
replicas,2,distcache,catch-up ms,1229,,
replicas,2,distcache,GET all nodes P16,1389488,,6.775
replicas,2,redis,SET P1,114253,0.303,0.559
replicas,2,redis,SET P16,615006,1.087,1.999
replicas,2,redis,catch-up ms,3,,
replicas,2,redis,GET all nodes P16,1566997,,1.607
replicas,3,distcache,SET P1,99975,0.271,2.239
replicas,3,distcache,SET P16,257898,1.951,16.495
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1372872,,12.479
replicas,3,redis,SET P1,114253,0.343,0.615
replicas,3,redis,SET P16,666222,1.127,1.751
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2195151,,1.655
replicas,5,distcache,SET P1,84193,0.335,4.079
replicas,5,distcache,SET P16,153692,3.495,25.535
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1301290,,26.111
replicas,5,redis,SET P1,106638,0.367,0.703
replicas,5,redis,SET P16,420521,1.743,3.159
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2418886,,4.735
```

## replicas-null

```
built distcache-server (4633442)
replicas-null 1      distcache      SET P1                       159872   runs 145402/159872/159936
replicas-null 1      redis          SET P1                       133289   runs 133289/133289/145455
replicas-null 1      distcache      SET P16                      999500   runs 999500/999500/1000000
replicas-null 1      redis          SET P16                      888099   runs 799360/888099/888494
replicas-null 2      distcache      SET P1                       123039   runs 123001/123039/123039
replicas-null 2      redis          SET P1                       114220   runs 114220/114220/114220
replicas-null 2      distcache      SET P16                      499875   runs 499750/499875/533191
replicas-null 2      redis          SET P16                      726744   runs 666222/726744/726744
replicas-null 3      distcache      SET P1                       114220   runs 114220/114220/114253
replicas-null 3      redis          SET P1                       114253   runs 114220/114253/123039
replicas-null 3      distcache      SET P16                      399840   runs 399840/399840/399840
replicas-null 3      redis          SET P16                      666222   runs 666222/666222/666222
replicas-null 5      distcache      SET P1                       114253   runs 114220/114253/114253
replicas-null 5      redis          SET P1                       114253   runs 114220/114253/114253
replicas-null 5      distcache      SET P16                      296165   runs 285592/296165/296165
replicas-null 5      redis          SET P16                      666222   runs 665779/666222/666222

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas-null,1,distcache,SET P1,159936,0.159,0.527
replicas-null,1,distcache,SET P16,999500,0.519,3.351
replicas-null,1,redis,SET P1,145455,0.271,0.487
replicas-null,1,redis,SET P16,888494,0.855,1.231
replicas-null,2,distcache,SET P1,123039,0.231,0.743
replicas-null,2,distcache,SET P16,499750,1.255,5.583
replicas-null,2,redis,SET P1,114220,0.247,0.463
replicas-null,2,redis,SET P16,726744,1.039,1.375
replicas-null,3,distcache,SET P1,114220,0.239,0.959
replicas-null,3,distcache,SET P16,399840,1.631,6.807
replicas-null,3,redis,SET P1,123039,0.295,0.591
replicas-null,3,redis,SET P16,666222,1.103,1.503
replicas-null,5,distcache,SET P1,114220,0.239,0.983
replicas-null,5,distcache,SET P16,296165,2.191,9.727
replicas-null,5,redis,SET P1,114220,0.287,0.583
replicas-null,5,redis,SET P16,665779,1.151,1.727
replicas-null,1,distcache,SET P1,159872,0.151,0.575
replicas-null,1,distcache,SET P16,999500,0.527,3.463
replicas-null,1,redis,SET P1,133289,0.263,0.487
replicas-null,1,redis,SET P16,888099,0.871,1.335
replicas-null,2,distcache,SET P1,123001,0.223,0.775
replicas-null,2,distcache,SET P16,533191,1.247,5.503
replicas-null,2,redis,SET P1,114220,0.247,0.439
replicas-null,2,redis,SET P16,666222,1.063,2.383
replicas-null,3,distcache,SET P1,114253,0.231,0.887
replicas-null,3,distcache,SET P16,399840,1.623,6.743
replicas-null,3,redis,SET P1,114220,0.271,0.527
replicas-null,3,redis,SET P16,666222,1.071,1.495
replicas-null,5,distcache,SET P1,114253,0.239,0.999
replicas-null,5,distcache,SET P16,296165,2.183,9.935
replicas-null,5,redis,SET P1,114253,0.279,0.535
replicas-null,5,redis,SET P16,666222,1.159,1.815
replicas-null,1,distcache,SET P1,145402,0.159,0.655
replicas-null,1,distcache,SET P16,1000000,0.527,3.511
replicas-null,1,redis,SET P1,133289,0.271,0.479
replicas-null,1,redis,SET P16,799360,0.863,1.207
replicas-null,2,distcache,SET P1,123039,0.231,0.671
replicas-null,2,distcache,SET P16,499875,1.263,5.719
replicas-null,2,redis,SET P1,114220,0.247,0.423
replicas-null,2,redis,SET P16,726744,1.031,1.391
replicas-null,3,distcache,SET P1,114220,0.231,0.791
replicas-null,3,distcache,SET P16,399840,1.639,6.607
replicas-null,3,redis,SET P1,114253,0.271,0.583
replicas-null,3,redis,SET P16,666222,1.111,1.527
replicas-null,5,distcache,SET P1,114253,0.247,1.143
replicas-null,5,distcache,SET P16,285592,2.247,10.039
replicas-null,5,redis,SET P1,114253,0.279,0.487
replicas-null,5,redis,SET P16,666222,1.159,1.927
```

## apply

```
built distcache-server (4633442)
apply     1      distcache      replica-apply SET         521795.28   runs 509960.95/521795.28/528747.63
apply     1      redis          replica-apply SET        1449186.72   runs 1119497.39/1449186.72/1502115.86

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
apply,1,distcache,replica-apply SET,528747.63,,
apply,1,redis,replica-apply SET,1119497.39,,
apply,1,distcache,replica-apply SET,521795.28,,
apply,1,redis,replica-apply SET,1449186.72,,
apply,1,distcache,replica-apply SET,509960.95,,
apply,1,redis,replica-apply SET,1502115.86,,
```

## cm-0

```
built distcache-server (4633442)
replicas  1      distcache      GET all nodes P16            547445   runs 516529/547445/562641
replicas  1      redis          GET all nodes P16           1062323   runs 960922/1062323/1082251
replicas  1      distcache      SET P1                        99975   runs 88849/99975/100000
replicas  1      redis          SET P1                       133289   runs 133289/133289/145402
replicas  1      distcache      SET P16                      444346   runs 444247/444346/470478
replicas  1      redis          SET P16                      888099   runs 799680/888099/888494

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,99975,0.463,1.007
replicas,1,distcache,SET P16,444247,1.575,7.735
replicas,1,distcache,GET all nodes P16,562641,,5.223
replicas,1,redis,SET P1,133289,0.279,0.575
replicas,1,redis,SET P16,799680,0.839,1.271
replicas,1,redis,GET all nodes P16,1082251,,0.975
replicas,1,distcache,SET P1,88849,0.487,1.479
replicas,1,distcache,SET P16,470478,1.519,6.735
replicas,1,distcache,GET all nodes P16,516529,,5.527
replicas,1,redis,SET P1,145402,0.279,0.487
replicas,1,redis,SET P16,888494,0.807,1.127
replicas,1,redis,GET all nodes P16,1062323,,1.103
replicas,1,distcache,SET P1,100000,0.479,1.071
replicas,1,distcache,SET P16,444346,1.543,7.047
replicas,1,distcache,GET all nodes P16,547445,,5.383
replicas,1,redis,SET P1,133289,0.271,0.471
replicas,1,redis,SET P16,888099,0.871,1.151
replicas,1,redis,GET all nodes P16,960922,,1.479
```

## cm-0,1

```
built distcache-server (4633442)
replicas  1      distcache      GET all nodes P16           1093294   runs 1043115/1093294/1107829
replicas  1      redis          GET all nodes P16           1102131   runs 1100514/1102131/1109468
replicas  1      distcache      SET P1                       123039   runs 106638/123039/123077
replicas  1      redis          SET P1                       133333   runs 133289/133333/145402
replicas  1      distcache      SET P16                      800000   runs 799680/800000/888494
replicas  1      redis          SET P16                      888099   runs 887311/888099/888494

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,106638,0.263,3.631
replicas,1,distcache,SET P16,800000,0.759,4.543
replicas,1,distcache,GET all nodes P16,1107829,,2.895
replicas,1,redis,SET P1,145402,0.279,0.487
replicas,1,redis,SET P16,887311,0.863,1.351
replicas,1,redis,GET all nodes P16,1100514,,1.175
replicas,1,distcache,SET P1,123039,0.215,3.519
replicas,1,distcache,SET P16,799680,0.727,4.535
replicas,1,distcache,GET all nodes P16,1043115,,3.191
replicas,1,redis,SET P1,133333,0.271,0.471
replicas,1,redis,SET P16,888099,0.887,1.319
replicas,1,redis,GET all nodes P16,1102131,,0.951
replicas,1,distcache,SET P1,123077,0.223,3.487
replicas,1,distcache,SET P16,888494,0.711,4.079
replicas,1,distcache,GET all nodes P16,1093294,,2.975
replicas,1,redis,SET P1,133289,0.271,0.503
replicas,1,redis,SET P16,888494,0.847,1.415
replicas,1,redis,GET all nodes P16,1109468,,0.927
```

## cm-0,1,4,5

```
built distcache-server (4633442)
replicas  1      distcache      GET all nodes P16           1185771   runs 1077586/1185771/1229508
replicas  1      redis          GET all nodes P16           1109468   runs 1064585/1109468/1113586
replicas  1      distcache      SET P1                       159936   runs 159936/159936/177699
replicas  1      redis          SET P1                       133289   runs 133289/133289/141995
replicas  1      distcache      SET P16                      999500   runs 999500/999500/1000000
replicas  1      redis          SET P16                      799680   runs 799360/799680/888494

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,177699,0.151,0.559
replicas,1,distcache,SET P16,999500,0.519,3.727
replicas,1,distcache,GET all nodes P16,1229508,,1.991
replicas,1,redis,SET P1,133289,0.279,0.511
replicas,1,redis,SET P16,799360,0.879,1.223
replicas,1,redis,GET all nodes P16,1109468,,0.927
replicas,1,distcache,SET P1,159936,0.151,0.599
replicas,1,distcache,SET P16,1000000,0.519,3.359
replicas,1,distcache,GET all nodes P16,1077586,,1.999
replicas,1,redis,SET P1,133289,0.279,0.471
replicas,1,redis,SET P16,799680,0.863,2.087
replicas,1,redis,GET all nodes P16,1064585,,0.951
replicas,1,distcache,SET P1,159936,0.151,0.711
replicas,1,distcache,SET P16,999500,0.519,3.359
replicas,1,distcache,GET all nodes P16,1185771,,1.999
replicas,1,redis,SET P1,141995,0.271,0.463
replicas,1,redis,SET P16,888494,0.855,1.191
replicas,1,redis,GET all nodes P16,1113586,,0.919
```
