# 2026-12-02 — multi-node setups in Docker, Linux i7-4790

Command (from the repository at f284cc7):

    REPS=3 BENCH_IMAGE=redis:8.4.8 BENCH_GOARCH=amd64 BENCH_SSH="ssh server@<host>" scripts/bench-cluster.sh

Machine: Intel Core i7-4790 (4 cores, 8 threads), Ubuntu, kernel 6.8, Docker.
One container per node, host networking, all server containers on CPUs
0,1,4,5 and redis-benchmark 8.4.8 on CPUs 2,3,6,7. Other services on the
machine (MongoDB, ClickHouse, PostgreSQL, MySQL containers) were running.
Median and the three runs, operations per second unless noted.

```
replicas  1      distcache      GET all nodes P16           1031637   runs 964630/1031637/1093294
replicas  1      redis          GET all nodes P16           1069900   runs 1048218/1069900/1102131
replicas  1      distcache      SET P1                       145402   runs 133289/145402/166044
replicas  1      redis          SET P1                       133289   runs 133289/133289/145402
replicas  1      distcache      SET P16                      888889   runs 888889/888889/888889
replicas  1      redis          SET P16                      888099   runs 799680/888099/888099
replicas  3      distcache      GET all nodes P16           1155449   runs 1129221/1155449/1156395
replicas  3      redis          GET all nodes P16           2107719   runs 2073014/2107719/2153590
replicas  3      distcache      SET P1                        99975   runs 99950/99975/99975
replicas  3      redis          SET P1                       114253   runs 114253/114253/114253
replicas  3      distcache      SET P16                      228467   runs 228337/228467/235100
replicas  3      redis          SET P16                      666001   runs 614628/666001/666001
replicas  3      distcache      catch-up ms                       7   runs 6/7/11
replicas  3      redis          catch-up ms                       6   runs 6/6/8
replicas  5      distcache      GET all nodes P16           1085071   runs 1065861/1085071/1096798
replicas  5      redis          GET all nodes P16           2463589   runs 2446873/2463589/2476725
replicas  5      distcache      SET P1                        79968   runs 79952/79968/79968
replicas  5      redis          SET P1                       106638   runs 106638/106638/106638
replicas  5      distcache      SET P16                      135437   runs 133191/135437/135465
replicas  5      redis          SET P16                      420521   runs 420521/420521/443853
replicas  5      distcache      catch-up ms                      13   runs 12/13/13
replicas  5      redis          catch-up ms                      12   runs 12/12/12
sharded   1      distcache      GET P1                       199900   runs 177699/199900/199900
sharded   1      redis          GET P1                       160000   runs 145402/160000/160000
sharded   1      distcache      GET P16                     1090513   runs 1090513/1090513/1090513
sharded   1      redis          GET P16                      999334   runs 999334/999334/999667
sharded   1      distcache      GET P16 c500                1088534   runs 1088139/1088534/1088929
sharded   1      redis          GET P16 c500                 920528   runs 919963/920528/920810
sharded   1      distcache      SET P1                       177384   runs 159617/177384/177699
sharded   1      redis          SET P1                       145402   runs 145402/145402/145402
sharded   1      distcache      SET P16                      922509   runs 922509/922509/922793
sharded   1      redis          SET P16                      856409   runs 856409/856409/856653
sharded   1      distcache      SET P16 c500                 921659   runs 921376/921659/921942
sharded   1      redis          SET P16 c500                 797872   runs 797660/797872/797872
sharded   3      redis-cluster  GET P1                       199900   runs 177620/199900/199900
sharded   3      redis-cluster  GET P16                     1713307   runs 1713307/1713307/1714286
sharded   3      redis-cluster  GET P16 c500                1708428   runs 1707456/1708428/1709402
sharded   3      redis-cluster  SET P1                       177778   runs 177541/177778/199900
sharded   3      redis-cluster  SET P16                     1332741   runs 1332741/1332741/1332741
sharded   3      redis-cluster  SET P16 c500                1494768   runs 1327434/1494768/1495513
sharded   5      redis-cluster  GET P1                       199900   runs 199900/199900/200000
sharded   5      redis-cluster  GET P16                     1998668   runs 1996008/1998668/1998668
sharded   5      redis-cluster  GET P16 c500                1993356   runs 1992032/1993356/1994681
sharded   5      redis-cluster  SET P1                       199800   runs 199700/199800/199900
sharded   5      redis-cluster  SET P16                     1499250   runs 1499250/1499250/1499250
sharded   5      redis-cluster  SET P16 c500                1496259   runs 1494024/1496259/1496259
```

Raw CSV (setup,nodes,kind,test,rps,p50_ms,p99_ms):

```
replicas,1,distcache,SET P1,166044,0.151,0.711
replicas,1,distcache,SET P16,888889,0.575,4.263
replicas,1,distcache,GET all nodes P16,1031637,,4.015
replicas,1,redis,SET P1,133289,0.271,0.487
replicas,1,redis,SET P16,799680,0.879,1.807
replicas,1,redis,GET all nodes P16,1102131,,0.999
replicas,3,distcache,SET P1,99975,0.263,2.871
replicas,3,distcache,SET P16,228467,2.055,19.839
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1129221,,17.023
replicas,3,redis,SET P1,114253,0.335,0.607
replicas,3,redis,SET P16,666001,1.119,2.023
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2153590,,1.647
replicas,5,distcache,SET P1,79952,0.327,4.815
replicas,5,distcache,SET P16,135437,3.711,31.487
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1065861,,31.823
replicas,5,redis,SET P1,106638,0.383,0.719
replicas,5,redis,SET P16,420521,1.759,3.247
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2476725,,4.983
sharded,1,distcache,SET P1,159617,0.135,1.919
sharded,1,distcache,GET P1,199900,0.135,0.671
sharded,1,distcache,SET P16,922509,0.591,4.047
sharded,1,distcache,GET P16,1090513,0.503,4.463
sharded,1,distcache,SET P16 c500,921942,7.439,21.247
sharded,1,distcache,GET P16 c500,1088929,6.183,21.311
sharded,1,redis,SET P1,145402,0.287,0.503
sharded,1,redis,GET P1,145402,0.279,0.535
sharded,1,redis,SET P16,856409,0.911,1.359
sharded,1,redis,GET P16,999334,0.735,1.039
sharded,1,redis,SET P16 c500,797872,8.255,17.823
sharded,1,redis,GET P16 c500,919963,6.983,13.615
sharded,3,redis-cluster,SET P1,177541,0.135,0.919
sharded,3,redis-cluster,GET P1,199900,0.135,0.343
sharded,3,redis-cluster,SET P16,1332741,0.431,1.263
sharded,3,redis-cluster,GET P16,1713307,0.287,0.911
sharded,3,redis-cluster,SET P16 c500,1494768,3.439,14.575
sharded,3,redis-cluster,GET P16 c500,1707456,3.263,12.175
sharded,5,redis-cluster,SET P1,199900,0.127,0.527
sharded,5,redis-cluster,GET P1,199900,0.127,0.375
sharded,5,redis-cluster,SET P16,1499250,0.351,3.519
sharded,5,redis-cluster,GET P16,1998668,0.255,3.303
sharded,5,redis-cluster,SET P16 c500,1496259,3.983,12.527
sharded,5,redis-cluster,GET P16 c500,1992032,2.735,9.991
replicas,1,distcache,SET P1,145402,0.159,0.695
replicas,1,distcache,SET P16,888889,0.583,4.535
replicas,1,distcache,GET all nodes P16,964630,,2.679
replicas,1,redis,SET P1,145402,0.271,0.511
replicas,1,redis,SET P16,888099,0.839,1.223
replicas,1,redis,GET all nodes P16,1048218,,1.095
replicas,3,distcache,SET P1,99975,0.263,2.831
replicas,3,distcache,SET P16,235100,2.047,19.151
replicas,3,distcache,catch-up ms,11,,
replicas,3,distcache,GET all nodes P16,1155449,,16.895
replicas,3,redis,SET P1,114253,0.335,0.583
replicas,3,redis,SET P16,614628,1.151,2.047
replicas,3,redis,catch-up ms,8,,
replicas,3,redis,GET all nodes P16,2107719,,1.631
replicas,5,distcache,SET P1,79968,0.327,4.887
replicas,5,distcache,SET P16,133191,3.727,33.919
replicas,5,distcache,catch-up ms,13,,
replicas,5,distcache,GET all nodes P16,1085071,,30.815
replicas,5,redis,SET P1,106638,0.375,0.703
replicas,5,redis,SET P16,420521,1.767,3.247
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2446873,,4.903
sharded,1,distcache,SET P1,177384,0.143,1.759
sharded,1,distcache,GET P1,199900,0.135,0.687
sharded,1,distcache,SET P16,922509,0.575,4.407
sharded,1,distcache,GET P16,1090513,0.495,3.975
sharded,1,distcache,SET P16 c500,921659,7.367,22.159
sharded,1,distcache,GET P16 c500,1088534,6.103,20.703
sharded,1,redis,SET P1,145402,0.287,0.495
sharded,1,redis,GET P1,160000,0.279,0.503
sharded,1,redis,SET P16,856653,0.911,1.231
sharded,1,redis,GET P16,999667,0.735,1.079
sharded,1,redis,SET P16 c500,797872,8.303,18.079
sharded,1,redis,GET P16 c500,920810,7.063,13.959
sharded,3,redis-cluster,SET P1,177778,0.135,0.375
sharded,3,redis-cluster,GET P1,177620,0.135,0.479
sharded,3,redis-cluster,SET P16,1332741,0.495,0.823
sharded,3,redis-cluster,GET P16,1713307,0.303,0.895
sharded,3,redis-cluster,SET P16 c500,1495513,3.623,13.879
sharded,3,redis-cluster,GET P16 c500,1709402,3.687,6.951
sharded,5,redis-cluster,SET P1,199800,0.127,0.559
sharded,5,redis-cluster,GET P1,200000,0.127,0.367
sharded,5,redis-cluster,SET P16,1499250,0.359,3.447
sharded,5,redis-cluster,GET P16,1996008,0.207,3.351
sharded,5,redis-cluster,SET P16 c500,1494024,3.919,12.135
sharded,5,redis-cluster,GET P16 c500,1993356,2.823,10.191
replicas,1,distcache,SET P1,133289,0.207,0.663
replicas,1,distcache,SET P16,888889,0.575,4.615
replicas,1,distcache,GET all nodes P16,1093294,,2.791
replicas,1,redis,SET P1,133289,0.271,0.479
replicas,1,redis,SET P16,888099,0.879,1.151
replicas,1,redis,GET all nodes P16,1069900,,0.943
replicas,3,distcache,SET P1,99950,0.271,2.511
replicas,3,distcache,SET P16,228337,2.119,19.119
replicas,3,distcache,catch-up ms,7,,
replicas,3,distcache,GET all nodes P16,1156395,,16.879
replicas,3,redis,SET P1,114253,0.343,0.623
replicas,3,redis,SET P16,666001,1.135,2.031
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2073014,,1.671
replicas,5,distcache,SET P1,79968,0.327,4.695
replicas,5,distcache,SET P16,135465,3.687,31.055
replicas,5,distcache,catch-up ms,13,,
replicas,5,distcache,GET all nodes P16,1096798,,31.055
replicas,5,redis,SET P1,106638,0.375,0.703
replicas,5,redis,SET P16,443853,1.703,3.023
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2463589,,5.047
sharded,1,distcache,SET P1,177699,0.151,1.151
sharded,1,distcache,GET P1,177699,0.135,0.959
sharded,1,distcache,SET P16,922793,0.591,4.255
sharded,1,distcache,GET P16,1090513,0.495,3.383
sharded,1,distcache,SET P16 c500,921376,7.431,22.063
sharded,1,distcache,GET P16 c500,1088139,6.159,19.519
sharded,1,redis,SET P1,145402,0.287,0.527
sharded,1,redis,GET P1,160000,0.279,0.503
sharded,1,redis,SET P16,856409,0.911,1.367
sharded,1,redis,GET P16,999334,0.759,1.071
sharded,1,redis,SET P16 c500,797660,7.879,15.663
sharded,1,redis,GET P16 c500,920528,7.095,14.527
sharded,3,redis-cluster,SET P1,199900,0.127,0.343
sharded,3,redis-cluster,GET P1,199900,0.135,0.367
sharded,3,redis-cluster,SET P16,1332741,0.383,1.271
sharded,3,redis-cluster,GET P16,1714286,0.303,0.903
sharded,3,redis-cluster,SET P16 c500,1327434,4.967,9.039
sharded,3,redis-cluster,GET P16 c500,1708428,2.783,10.967
sharded,5,redis-cluster,SET P1,199700,0.127,0.591
sharded,5,redis-cluster,GET P1,199900,0.127,0.359
sharded,5,redis-cluster,SET P16,1499250,0.359,3.447
sharded,5,redis-cluster,GET P16,1998668,0.223,3.327
sharded,5,redis-cluster,SET P16 c500,1496259,3.951,12.535
sharded,5,redis-cluster,GET P16 c500,1994681,2.791,10.047
```
