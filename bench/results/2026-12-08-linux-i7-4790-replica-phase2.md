# Replica fan-out phases 2 and 4 results, Linux server, 2026-12-08

Intel Core i7-4790 (4 cores, 8 threads), Ubuntu, kernel 6.8; Redis 8.4.8 in
Docker. Servers pinned to CPUs 0,1,4,5 and load tools to 2,3,6,7 unless a
block says otherwise ("split" runs: master on 0,4, replicas on 1,5).
`docs/benchmarks.md` ("Replica fan-out phases 2 and 4") explains the runs.
Builds: "old" is 1bcde0a (phase 1), "new" is ae28e21 (phases 2 and 4 before
the fix wave), "fixed" is 2ba3dcf (the branch head, after the fix wave). Every
block names its build. Binaries were built from detached worktrees at those
commits. The old and new worktrees also held untracked bench scripts
(`scripts/bench-cluster-ra.sh`, `scripts/bench-compare-aof.sh`), so
`go version -m` reports `vcs.modified=true` for their binaries; the source was
unchanged. The profiled binary is the one exception (see its block). Containers of other projects were running on the host;
load-average snapshots are at the end of this file.

## Same commands as before, AOF off: old (1bcde0a) against new (ae28e21)

`REPS=5 scripts/bench-compare.sh old=1bcde0a new=ae28e21 redis`. Thousands of
operations per second: median, ratio to old, then the five runs.

```
built old (1bcde0a)
built new (ae28e21)
cell               test  | old                        | new                        | redis                     
P1 c50             get   |   223 1.00x (213/222/223/223/232) |   225 1.01x (222/224/225/226/232) |   133 0.60x (128/133/133/135/137)
P1 c50             set   |   210 1.00x (196/204/210/211/214) |   216 1.03x (210/213/216/217/218) |   130 0.62x (121/127/130/132/132)
P16 c50            get   |  1561 1.00x (1554/1555/1561/1580/1601) |  1592 1.02x (1151/1512/1592/1615/1625) |  1000 0.64x (983/995/1000/1001/1002)
P16 c50            set   |  1294 1.00x (1249/1280/1294/1295/1320) |  1313 1.01x (1276/1295/1313/1338/1347) |   863 0.67x (854/862/863/865/865)
P16 c500           get   |  1537 1.00x (1467/1481/1537/1561/1578) |  1593 1.04x (1535/1571/1593/1596/1619) |   863 0.56x (818/838/863/903/932)
P16 c500           set   |  1315 1.00x (1257/1306/1315/1317/1342) |  1357 1.03x (1331/1351/1357/1357/1363) |   777 0.59x (769/774/777/784/800)
P16 c50 spread     hset  |  1087 1.00x (1024/1053/1087/1100/1104) |  1107 1.02x (1074/1092/1107/1142/1150) |   775 0.71x (741/762/775/777/781)
P16 c50 spread     sadd  |  1035 1.00x (983/1025/1035/1041/1073) |  1039 1.00x (816/1036/1039/1069/1088) |   688 0.66x (605/630/688/699/699)
P16 c50 spread     zadd  |   832 1.00x (749/818/832/846/869) |   869 1.04x (842/868/869/869/904) |   553 0.66x (490/547/553/554/556)
P16 c50 one key    sadd  |   850 1.00x (795/839/850/862/864) |   886 1.04x (879/879/886/891/906) |   784 0.92x (722/782/784/785/791)
P16 c50 one key    zadd  |   433 1.00x (424/432/433/438/448) |   450 1.04x (430/444/450/453/458) |   274 0.63x (243/273/274/275/277)
P1 c50 one key     zadd  |   215 1.00x (199/209/215/216/217) |   215 1.00x (210/212/215/216/218) |   105 0.49x (95/105/105/106/106)
```

## Same commands, `appendonly yes`, `appendfsync everysec`: old (1bcde0a) against new (ae28e21)

Same script with AOF on (a local AOF variant of `bench-compare.sh`), REPS=5.

```
built old (1bcde0a)
built new (ae28e21)
cell               test  | old                        | new                        | redis                     
P1 c50             get   |   220 1.00x (195/212/220/222/223) |   227 1.03x (196/198/227/229/229) |   134 0.61x (131/134/134/134/135)
P1 c50             set   |   207 1.00x (171/205/207/208/209) |   208 1.00x (155/204/208/209/210) |   121 0.59x (116/119/121/122/122)
P16 c50            get   |  1522 1.00x (1472/1520/1522/1571/1577) |  1557 1.02x (1358/1555/1557/1587/1589) |   995 0.65x (974/979/995/997/998)
P16 c50            set   |  1088 1.00x (1033/1061/1088/1095/1102) |  1040 0.96x (918/927/1040/1060/1071) |   637 0.59x (630/636/637/638/646)
P16 c500           get   |  1552 1.00x (1443/1548/1552/1575/1577) |  1571 1.01x (1353/1419/1571/1610/1623) |   907 0.58x (875/894/907/927/933)
P16 c500           set   |  1116 1.00x (1094/1106/1116/1138/1142) |  1163 1.04x (1051/1137/1163/1176/1184) |   591 0.53x (548/575/591/591/605)
P16 c50 spread     hset  |   876 1.00x (796/866/876/927/930) |   884 1.01x (787/834/884/894/931) |   568 0.65x (560/563/568/571/574)
P16 c50 spread     sadd  |   867 1.00x (756/864/867/901/906) |   875 1.01x (797/802/875/879/901) |   525 0.61x (522/524/525/530/536)
P16 c50 spread     zadd  |   712 1.00x (674/686/712/718/753) |   704 0.99x (633/640/704/735/736) |   424 0.60x (418/420/424/424/427)
P16 c50 one key    sadd  |   768 1.00x (713/745/768/786/806) |   759 0.99x (717/717/759/803/824) |   687 0.90x (680/683/687/695/698)
P16 c50 one key    zadd  |   385 1.00x (356/385/385/398/413) |   393 1.02x (346/391/393/404/405) |   233 0.61x (228/229/233/234/235)
P1 c50 one key     zadd  |   186 1.00x (163/183/186/192/196) |   187 1.00x (162/184/187/189/191) |    97 0.52x (90/94/97/98/98)
```

## `appendfsync everysec` rerun: old (1bcde0a) against fixed (2ba3dcf)

Rerun after the P16 c50 `set` cell above came out at 0.96. No Redis column.

```
built old (1bcde0a)
built new (2ba3dcf)
cell               test  | old                        | new                       
P1 c50             get   |   227 1.00x (194/214/227/237/237) |   242 1.07x (226/237/242/242/246)
P1 c50             set   |   187 1.00x (166/183/187/192/195) |   187 1.00x (182/182/187/189/191)
P16 c50            get   |  1533 1.00x (1422/1493/1533/1540/1564) |  1582 1.03x (1534/1572/1582/1592/1617)
P16 c50            set   |  1079 1.00x (1039/1074/1079/1093/1094) |  1065 0.99x (1043/1045/1065/1078/1096)
P16 c500           get   |  1494 1.00x (1422/1487/1494/1519/1586) |  1560 1.04x (1504/1552/1560/1576/1622)
P16 c500           set   |  1106 1.00x (1098/1102/1106/1116/1148) |  1180 1.07x (1106/1148/1180/1183/1196)
P16 c50 spread     hset  |   899 1.00x (885/886/899/914/916) |   929 1.03x (831/905/929/933/945)
P16 c50 spread     sadd  |   872 1.00x (857/864/872/875/880) |   882 1.01x (820/880/882/914/916)
P16 c50 spread     zadd  |   744 1.00x (706/743/744/754/759) |   730 0.98x (665/716/730/754/767)
P16 c50 one key    sadd  |   792 1.00x (776/789/792/795/797) |   795 1.00x (736/792/795/804/816)
P16 c50 one key    zadd  |   407 1.00x (399/404/407/410/411) |   397 0.98x (370/388/397/407/416)
P1 c50 one key     zadd  |   196 1.00x (180/192/196/197/199) |   192 0.98x (159/191/192/194/197)
```

## Microbenchmarks, first run: old (1bcde0a) against new (ae28e21)

Inside `golang:1.27` on the host, CPUs 0-3; old and new alternate, 5 rounds:
`go test -run ^$ -bench . -benchmem -count=1 ./src/internal/server ./src/internal/resp ./src/internal/storage`.
Benchmark lines only, in the order they ran.

```
old:BenchmarkPropagateReplicas/0-4  	 6562170	       178.2 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/1-4  	 5581636	       213.2 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/2-4  	 4603558	       250.5 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/4-4  	 4158222	       299.8 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/8-4  	 3605408	       302.3 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkExecGet-4              	 1253793	       962.9 ns/op	      80 B/op	       5 allocs/op
old:BenchmarkExecSet-4              	  940860	      1269 ns/op	     192 B/op	       8 allocs/op
old:BenchmarkProcessCommandGet-4    	 3122680	       377.5 ns/op	       8 B/op	       1 allocs/op
old:BenchmarkParallelGet-4          	 3622992	       298.8 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkParallelSet-4          	 2677171	       456.8 ns/op	     240 B/op	       9 allocs/op
old:BenchmarkParallelHotKeyGet-4    	 4113570	       310.0 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkPipeline16-4           	  661824	      2054 ns/op	      77 B/op	       5 allocs/op
old:BenchmarkParallelHotKeySAdd-4   	  928966	      1122 ns/op	     225 B/op	       8 allocs/op
old:BenchmarkParallelHotKeyZAdd-4   	  766364	      1383 ns/op	     273 B/op	      10 allocs/op
old:BenchmarkReadCommand-4   	 5262118	       395.6 ns/op	 113.76 MB/s	     114 B/op	       4 allocs/op
old:BenchmarkWriteBulk-4     	73699819	        15.91 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkShardOf-4   	122548093	         9.581 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkLookup-4    	10778652	       114.7 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkSet-4       	 4300750	       308.5 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkPropagateReplicas/0-4  	 8462955	       131.1 ns/op	      39 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/1-4  	10400542	       121.7 ns/op	      38 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/2-4  	10414640	       120.4 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/4-4  	 9264352	       117.9 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/8-4  	 9805963	       125.0 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkExecGet-4              	 1447228	       846.5 ns/op	      80 B/op	       5 allocs/op
new:BenchmarkExecSet-4              	 1000000	      1053 ns/op	     192 B/op	       8 allocs/op
new:BenchmarkProcessCommandGet-4    	 3588309	       323.5 ns/op	       8 B/op	       1 allocs/op
new:BenchmarkParallelGet-4          	 5229184	       232.1 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkParallelSet-4          	 3516289	       334.2 ns/op	     240 B/op	       9 allocs/op
new:BenchmarkParallelHotKeyGet-4    	 4872030	       232.6 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkPipeline16-4           	  729768	      1636 ns/op	      69 B/op	       4 allocs/op
new:BenchmarkParallelHotKeySAdd-4   	 1015693	      1241 ns/op	     223 B/op	       8 allocs/op
new:BenchmarkParallelHotKeyZAdd-4   	  875834	      1436 ns/op	     280 B/op	      10 allocs/op
new:BenchmarkApplySet-4             	 1342520	       800.1 ns/op	     184 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/1-4    	 1301949	       827.2 ns/op	     184 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/2-4    	 1900502	       647.6 ns/op	     182 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/4-4    	 2400032	       569.3 ns/op	     180 B/op	       5 allocs/op
new:BenchmarkReadCommand-4   	 6166086	       349.7 ns/op	 128.67 MB/s	     104 B/op	       2 allocs/op
new:BenchmarkWriteBulk-4     	75830842	        15.12 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkShardOf-4   	137477194	         8.734 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkLookup-4    	10625394	       116.7 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkSet-4       	 3152167	       652.4 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkPropagateReplicas/0-4  	 6607807	       174.8 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/1-4  	 5450227	       205.1 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/2-4  	 4714861	       214.2 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/4-4  	 4137390	       282.1 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/8-4  	 3751640	       314.9 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkExecGet-4              	 1000000	      1066 ns/op	      80 B/op	       5 allocs/op
old:BenchmarkExecSet-4              	  774386	      1862 ns/op	     192 B/op	       8 allocs/op
old:BenchmarkProcessCommandGet-4    	 2843089	       414.6 ns/op	       8 B/op	       1 allocs/op
old:BenchmarkParallelGet-4          	 3868417	       272.3 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkParallelSet-4          	 2574307	       388.6 ns/op	     240 B/op	       9 allocs/op
old:BenchmarkParallelHotKeyGet-4    	 4279268	       272.2 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkPipeline16-4           	  754977	      2242 ns/op	      77 B/op	       5 allocs/op
old:BenchmarkParallelHotKeySAdd-4   	 1123892	      1197 ns/op	     221 B/op	       8 allocs/op
old:BenchmarkParallelHotKeyZAdd-4   	  886040	      1361 ns/op	     282 B/op	      10 allocs/op
old:BenchmarkReadCommand-4   	 3986550	       411.3 ns/op	 109.41 MB/s	     114 B/op	       4 allocs/op
old:BenchmarkWriteBulk-4     	75641892	        15.18 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkShardOf-4   	143661999	         8.348 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkLookup-4    	10366022	       105.5 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkSet-4       	 4047751	       375.2 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkPropagateReplicas/0-4  	 9291661	       125.2 ns/op	      39 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/1-4  	 9682221	       122.8 ns/op	      38 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/2-4  	10226280	       116.9 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/4-4  	 9970203	       117.6 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/8-4  	10376000	       118.7 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkExecGet-4              	 1788742	       692.2 ns/op	      80 B/op	       5 allocs/op
new:BenchmarkExecSet-4              	  968348	      1054 ns/op	     192 B/op	       8 allocs/op
new:BenchmarkProcessCommandGet-4    	 3336589	       338.7 ns/op	       8 B/op	       1 allocs/op
new:BenchmarkParallelGet-4          	 5255227	       232.2 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkParallelSet-4          	 3602286	       337.2 ns/op	     240 B/op	       9 allocs/op
new:BenchmarkParallelHotKeyGet-4    	 5014188	       237.5 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkPipeline16-4           	  779566	      1677 ns/op	      69 B/op	       4 allocs/op
new:BenchmarkParallelHotKeySAdd-4   	 1060628	      1201 ns/op	     222 B/op	       8 allocs/op
new:BenchmarkParallelHotKeyZAdd-4   	  720249	      1617 ns/op	     275 B/op	      10 allocs/op
new:BenchmarkApplySet-4             	 1319323	       804.0 ns/op	     184 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/1-4    	 1377180	       815.7 ns/op	     184 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/2-4    	 2229672	       584.2 ns/op	     181 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/4-4    	 2821638	       409.1 ns/op	     179 B/op	       5 allocs/op
new:BenchmarkReadCommand-4   	 6690087	       340.2 ns/op	 132.29 MB/s	     104 B/op	       2 allocs/op
new:BenchmarkWriteBulk-4     	76285684	        15.15 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkShardOf-4   	142753975	         8.398 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkLookup-4    	11253987	       103.0 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkSet-4       	 2506756	       545.1 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkPropagateReplicas/0-4  	 6674217	       173.5 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/1-4  	 5593860	       216.2 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/2-4  	 4368756	       266.8 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/4-4  	 4160571	       287.1 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/8-4  	 3770739	       321.4 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkExecGet-4              	 1218406	      1064 ns/op	      80 B/op	       5 allocs/op
old:BenchmarkExecSet-4              	  567742	      2217 ns/op	     192 B/op	       8 allocs/op
old:BenchmarkProcessCommandGet-4    	 2782927	       388.6 ns/op	       8 B/op	       1 allocs/op
old:BenchmarkParallelGet-4          	 3861728	       273.9 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkParallelSet-4          	 2904380	       386.3 ns/op	     240 B/op	       9 allocs/op
old:BenchmarkParallelHotKeyGet-4    	 4362524	       270.7 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkPipeline16-4           	  744246	      2417 ns/op	      77 B/op	       5 allocs/op
old:BenchmarkParallelHotKeySAdd-4   	 1080805	      1128 ns/op	     222 B/op	       8 allocs/op
old:BenchmarkParallelHotKeyZAdd-4   	  711891	      1571 ns/op	     275 B/op	      10 allocs/op
old:BenchmarkReadCommand-4   	 3320436	       530.7 ns/op	  84.80 MB/s	     114 B/op	       4 allocs/op
old:BenchmarkWriteBulk-4     	70238977	        15.72 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkShardOf-4   	141866488	         8.414 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkLookup-4    	11461399	       103.1 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkSet-4       	 4541881	       531.1 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkPropagateReplicas/0-4  	 9105813	       127.2 ns/op	      39 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/1-4  	 9820489	       124.1 ns/op	      38 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/2-4  	10007872	       119.6 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/4-4  	 9985216	       116.1 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/8-4  	10448032	       115.6 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkExecGet-4              	 1813312	       682.6 ns/op	      80 B/op	       5 allocs/op
new:BenchmarkExecSet-4              	 1000000	      1024 ns/op	     192 B/op	       8 allocs/op
new:BenchmarkProcessCommandGet-4    	 3515904	       324.2 ns/op	       8 B/op	       1 allocs/op
new:BenchmarkParallelGet-4          	 5202135	       245.0 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkParallelSet-4          	 3539788	       364.0 ns/op	     240 B/op	       9 allocs/op
new:BenchmarkParallelHotKeyGet-4    	 4772517	       238.1 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkPipeline16-4           	  772264	      1562 ns/op	      69 B/op	       4 allocs/op
new:BenchmarkParallelHotKeySAdd-4   	 1077706	      1119 ns/op	     222 B/op	       8 allocs/op
new:BenchmarkParallelHotKeyZAdd-4   	  847894	      1371 ns/op	     275 B/op	      10 allocs/op
new:BenchmarkApplySet-4             	 1381088	       809.4 ns/op	     184 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/1-4    	 1518568	       800.0 ns/op	     183 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/2-4    	 1858466	       544.5 ns/op	     182 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/4-4    	 2598751	       403.4 ns/op	     180 B/op	       5 allocs/op
new:BenchmarkReadCommand-4   	 5756037	       508.2 ns/op	  88.55 MB/s	     104 B/op	       2 allocs/op
new:BenchmarkWriteBulk-4     	69100030	        15.52 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkShardOf-4   	135849159	         8.690 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkLookup-4    	11491608	       104.4 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkSet-4       	 4665940	       598.5 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkPropagateReplicas/0-4  	 7396256	       162.9 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/1-4  	 5781434	       203.9 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/2-4  	 4360743	       264.1 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/4-4  	 4137994	       297.6 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/8-4  	 3806214	       311.7 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkExecGet-4              	 1540678	       789.6 ns/op	      80 B/op	       5 allocs/op
old:BenchmarkExecSet-4              	 1000000	      2177 ns/op	     192 B/op	       8 allocs/op
old:BenchmarkProcessCommandGet-4    	 2695442	       397.3 ns/op	       8 B/op	       1 allocs/op
old:BenchmarkParallelGet-4          	 4299615	       271.7 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkParallelSet-4          	 3091995	       393.8 ns/op	     240 B/op	       9 allocs/op
old:BenchmarkParallelHotKeyGet-4    	 4311050	       288.2 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkPipeline16-4           	  737348	      2544 ns/op	      77 B/op	       5 allocs/op
old:BenchmarkParallelHotKeySAdd-4   	 1126852	      1146 ns/op	     221 B/op	       8 allocs/op
old:BenchmarkParallelHotKeyZAdd-4   	  936328	      1427 ns/op	     285 B/op	      10 allocs/op
old:BenchmarkReadCommand-4   	 3339956	       544.7 ns/op	  82.62 MB/s	     114 B/op	       4 allocs/op
old:BenchmarkWriteBulk-4     	76620541	        15.34 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkShardOf-4   	139584074	         8.595 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkLookup-4    	10937061	       104.1 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkSet-4       	 5331855	       407.9 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkPropagateReplicas/0-4  	 9210714	       125.5 ns/op	      39 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/1-4  	 9768925	       120.2 ns/op	      38 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/2-4  	10371943	       116.1 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/4-4  	 9794868	       115.8 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/8-4  	10567332	       119.8 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkExecGet-4              	 1767458	       669.8 ns/op	      80 B/op	       5 allocs/op
new:BenchmarkExecSet-4              	 1207210	      1008 ns/op	     192 B/op	       8 allocs/op
new:BenchmarkProcessCommandGet-4    	 3624789	       322.8 ns/op	       8 B/op	       1 allocs/op
new:BenchmarkParallelGet-4          	 5213775	       232.3 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkParallelSet-4          	 3597512	       344.1 ns/op	     240 B/op	       9 allocs/op
new:BenchmarkParallelHotKeyGet-4    	 4456225	       244.4 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkPipeline16-4           	  795358	      1556 ns/op	      69 B/op	       4 allocs/op
new:BenchmarkParallelHotKeySAdd-4   	  926937	      1194 ns/op	     226 B/op	       8 allocs/op
new:BenchmarkParallelHotKeyZAdd-4   	  732460	      1447 ns/op	     275 B/op	      10 allocs/op
new:BenchmarkApplySet-4             	 1380499	       806.7 ns/op	     184 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/1-4    	 1491379	       775.6 ns/op	     183 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/2-4    	 2236323	       551.9 ns/op	     181 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/4-4    	 2782996	       443.0 ns/op	     179 B/op	       5 allocs/op
new:BenchmarkReadCommand-4   	 5714355	       350.9 ns/op	 128.26 MB/s	     104 B/op	       2 allocs/op
new:BenchmarkWriteBulk-4     	71085436	        15.42 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkShardOf-4   	144381087	         8.329 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkLookup-4    	11731836	       103.2 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkSet-4       	 2645191	       462.5 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkPropagateReplicas/0-4  	 6888571	       174.1 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/1-4  	 5672319	       210.2 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/2-4  	 4530136	       239.2 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/4-4  	 4116141	       277.3 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkPropagateReplicas/8-4  	 3859652	       318.9 ns/op	      37 B/op	       0 allocs/op
old:BenchmarkExecGet-4              	 1000000	      1025 ns/op	      80 B/op	       5 allocs/op
old:BenchmarkExecSet-4              	  594337	      2217 ns/op	     192 B/op	       8 allocs/op
old:BenchmarkProcessCommandGet-4    	 2988148	       384.7 ns/op	       8 B/op	       1 allocs/op
old:BenchmarkParallelGet-4          	 4286852	       265.9 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkParallelSet-4          	 3063337	       433.9 ns/op	     240 B/op	       9 allocs/op
old:BenchmarkParallelHotKeyGet-4    	 4192566	       267.4 ns/op	     112 B/op	       6 allocs/op
old:BenchmarkPipeline16-4           	  740364	      1767 ns/op	      77 B/op	       5 allocs/op
old:BenchmarkParallelHotKeySAdd-4   	  900951	      1185 ns/op	     225 B/op	       8 allocs/op
old:BenchmarkParallelHotKeyZAdd-4   	  865678	      1408 ns/op	     278 B/op	      10 allocs/op
old:BenchmarkReadCommand-4   	 4232712	       522.9 ns/op	  86.06 MB/s	     114 B/op	       4 allocs/op
old:BenchmarkWriteBulk-4     	70009048	        15.94 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkShardOf-4   	142908645	         8.399 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkLookup-4    	11320675	       103.4 ns/op	       0 B/op	       0 allocs/op
old:BenchmarkSet-4       	 2752868	       622.9 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkPropagateReplicas/0-4  	 9267682	       126.1 ns/op	      39 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/1-4  	 9883334	       122.5 ns/op	      38 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/2-4  	10365754	       116.9 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/4-4  	 9900632	       119.1 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkPropagateReplicas/8-4  	10279294	       119.2 ns/op	      37 B/op	       0 allocs/op
new:BenchmarkExecGet-4              	 1768452	       678.7 ns/op	      80 B/op	       5 allocs/op
new:BenchmarkExecSet-4              	 1270448	       955.0 ns/op	     192 B/op	       8 allocs/op
new:BenchmarkProcessCommandGet-4    	 3567553	       330.5 ns/op	       8 B/op	       1 allocs/op
new:BenchmarkParallelGet-4          	 5098527	       232.3 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkParallelSet-4          	 3573782	       354.5 ns/op	     240 B/op	       9 allocs/op
new:BenchmarkParallelHotKeyGet-4    	 4871095	       238.0 ns/op	     112 B/op	       6 allocs/op
new:BenchmarkPipeline16-4           	  773424	      1661 ns/op	      69 B/op	       4 allocs/op
new:BenchmarkParallelHotKeySAdd-4   	 1000000	      1012 ns/op	     224 B/op	       8 allocs/op
new:BenchmarkParallelHotKeyZAdd-4   	  757831	      1469 ns/op	     274 B/op	      10 allocs/op
new:BenchmarkApplySet-4             	 1513090	       823.6 ns/op	     183 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/1-4    	 1456330	       837.3 ns/op	     183 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/2-4    	 2140899	       555.5 ns/op	     181 B/op	       5 allocs/op
new:BenchmarkApplySetWorkers/4-4    	 2735017	       437.9 ns/op	     180 B/op	       5 allocs/op
new:BenchmarkReadCommand-4   	 4357914	       304.6 ns/op	 147.75 MB/s	     104 B/op	       2 allocs/op
new:BenchmarkWriteBulk-4     	78680058	        14.72 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkShardOf-4   	143253688	         8.383 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkLookup-4    	11079784	       103.8 ns/op	       0 B/op	       0 allocs/op
new:BenchmarkSet-4       	 3315574	       633.2 ns/op	      72 B/op	       2 allocs/op
```

## Microbenchmark rerun: storage `BenchmarkSet`, ×10 alternating

In `golang:1.27` on the host, `go test -run ^$ -bench ^BenchmarkSet$ -benchmem -count=1 ./src/internal/storage`
ten times per tree, alternating, then `TestPsync_PartialResyncDoesNotStallWriters` ×3 per tree.
The file does not record which phase 2/4 commit the "new" tree held;
`src/internal/storage` is the same in ae28e21 and 2ba3dcf.

```
old:BenchmarkSet-4   	 3386342	       650.3 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 3618748	       300.9 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 3851583	       693.4 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 4612299	       526.9 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 2956149	       495.4 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 2896486	       552.7 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 2706894	       467.1 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 2858721	       547.2 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 2820999	       534.3 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 3403204	       393.9 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 3025503	       680.7 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 4407192	       605.0 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 4673547	       442.1 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 4846160	       696.0 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 3933708	       545.7 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 3187693	       485.3 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 4185433	       376.7 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 2511210	       526.7 ns/op	      72 B/op	       2 allocs/op
old:BenchmarkSet-4   	 3298256	       598.8 ns/op	      72 B/op	       2 allocs/op
new:BenchmarkSet-4   	 3537265	       549.4 ns/op	      72 B/op	       2 allocs/op
== psync test old
old:--- PASS: TestPsync_PartialResyncDoesNotStallWriters (2.13s)
old:--- PASS: TestPsync_PartialResyncDoesNotStallWriters (2.13s)
old:--- PASS: TestPsync_PartialResyncDoesNotStallWriters (2.13s)
old:PASS
old:ok  	github.com/rabbicse/distcache/src/internal/server	6.405s
== psync test new
new:--- PASS: TestPsync_PartialResyncDoesNotStallWriters (2.14s)
new:--- PASS: TestPsync_PartialResyncDoesNotStallWriters (2.12s)
new:--- PASS: TestPsync_PartialResyncDoesNotStallWriters (2.12s)
new:PASS
new:ok  	github.com/rabbicse/distcache/src/internal/server	6.398s
```

## Real replicas, replicas share the master's CPUs 0,1,4,5: old (1bcde0a)

`SETUPS=replicas NODES="1 3 5" REPS=3` with a local copy of `scripts/bench-cluster.sh` that passes
extra arguments to the replicas. n is nodes (n=3 is a master and 2 replicas). Summary (median and
three runs), then every raw row; the p99 column of the raw rows is the source of the p99 figures.

```
built distcache-server (1bcde0a)
cpus: master/servers 0,1,4,5, replicas 0,1,4,5, client 2,3,6,7, apply 0
round 1 done
round 2 done
round 3 done
replicas  1      distcache      GET all nodes P16           1205788   runs 1150307/1205788/1209677
replicas  1      redis          GET all nodes P16           1084599   runs 1058574/1084599/1108647
replicas  1      distcache      SET P1                       145402   runs 145402/145402/159936
replicas  1      redis          SET P1                       133289   runs 133244/133289/133289
replicas  1      distcache      SET P16                      999500   runs 999001/999500/999500
replicas  1      redis          SET P16                      888494   runs 799360/888494/888494
replicas  3      distcache      GET all nodes P16           1407286   runs 1388742/1407286/1408546
replicas  3      redis          GET all nodes P16           2038784   runs 2001474/2038784/2249323
replicas  3      distcache      SET P1                       114253   runs 106638/114253/114253
replicas  3      redis          SET P1                       114253   runs 114253/114253/114253
replicas  3      distcache      SET P16                      470478   runs 470367/470478/499875
replicas  3      redis          SET P16                      615006   runs 570939/615006/666222
replicas  3      distcache      catch-up ms                    2241   runs 2240/2241/2547
replicas  3      redis          catch-up ms                       6   runs 6/6/8
replicas  5      distcache      GET all nodes P16           1298138   runs 1284716/1298138/1308457
replicas  5      redis          GET all nodes P16           2381053   runs 2308210/2381053/2453553
replicas  5      distcache      SET P1                        94096   runs 94073/94096/94096
replicas  5      redis          SET P1                       106638   runs 106638/106638/106667
replicas  5      distcache      SET P16                      210349   runs 194894/210349/210349
replicas  5      redis          SET P16                      420433   runs 420433/420433/420521
replicas  5      distcache      catch-up ms                     449   runs 12/449/826
replicas  5      redis          catch-up ms                      12   runs 12/12/13

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,159936,0.159,0.775
replicas,1,distcache,SET P16,999500,0.519,3.447
replicas,1,distcache,GET all nodes P16,1209677,,2.055
replicas,1,redis,SET P1,133244,0.271,0.487
replicas,1,redis,SET P16,888494,0.871,1.239
replicas,1,redis,GET all nodes P16,1058574,,1.159
replicas,3,distcache,SET P1,114253,0.247,2.111
replicas,3,distcache,SET P16,470367,0.775,10.943
replicas,3,distcache,catch-up ms,2240,,
replicas,3,distcache,GET all nodes P16,1408546,,12.399
replicas,3,redis,SET P1,114253,0.343,0.623
replicas,3,redis,SET P16,615006,1.135,2.111
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2001474,,1.679
replicas,5,distcache,SET P1,94096,0.287,3.783
replicas,5,distcache,SET P16,194894,1.399,27.919
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1284716,,26.479
replicas,5,redis,SET P1,106638,0.367,0.687
replicas,5,redis,SET P16,420433,1.799,3.255
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2453553,,5.039
replicas,1,distcache,SET P1,145402,0.183,0.631
replicas,1,distcache,SET P16,999001,0.519,3.223
replicas,1,distcache,GET all nodes P16,1205788,,2.015
replicas,1,redis,SET P1,133289,0.271,0.479
replicas,1,redis,SET P16,888494,0.839,1.327
replicas,1,redis,GET all nodes P16,1108647,,0.911
replicas,3,distcache,SET P1,106638,0.247,1.535
replicas,3,distcache,SET P16,470478,0.767,11.111
replicas,3,distcache,catch-up ms,2241,,
replicas,3,distcache,GET all nodes P16,1407286,,12.375
replicas,3,redis,SET P1,114253,0.343,0.631
replicas,3,redis,SET P16,666222,1.111,1.655
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2038784,,1.727
replicas,5,distcache,SET P1,94096,0.287,3.519
replicas,5,distcache,SET P16,210349,1.255,24.767
replicas,5,distcache,catch-up ms,449,,
replicas,5,distcache,GET all nodes P16,1308457,,26.575
replicas,5,redis,SET P1,106667,0.375,0.727
replicas,5,redis,SET P16,420433,1.679,3.143
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2381053,,4.855
replicas,1,distcache,SET P1,145402,0.159,0.575
replicas,1,distcache,SET P16,999500,0.527,3.343
replicas,1,distcache,GET all nodes P16,1150307,,2.031
replicas,1,redis,SET P1,133289,0.279,0.471
replicas,1,redis,SET P16,799360,0.855,1.351
replicas,1,redis,GET all nodes P16,1084599,,1.023
replicas,3,distcache,SET P1,114253,0.247,1.903
replicas,3,distcache,SET P16,499875,0.751,10.975
replicas,3,distcache,catch-up ms,2547,,
replicas,3,distcache,GET all nodes P16,1388742,,12.759
replicas,3,redis,SET P1,114253,0.335,0.615
replicas,3,redis,SET P16,570939,1.231,2.191
replicas,3,redis,catch-up ms,8,,
replicas,3,redis,GET all nodes P16,2249323,,1.727
replicas,5,distcache,SET P1,94073,0.295,3.711
replicas,5,distcache,SET P16,210349,1.303,24.895
replicas,5,distcache,catch-up ms,826,,
replicas,5,distcache,GET all nodes P16,1298138,,25.039
replicas,5,redis,SET P1,106638,0.375,0.719
replicas,5,redis,SET P16,420521,1.695,3.167
replicas,5,redis,catch-up ms,13,,
replicas,5,redis,GET all nodes P16,2308210,,4.807
```

## Real replicas, replicas share the master's CPUs 0,1,4,5: new (ae28e21), `--replica-apply-workers 1`

`SETUPS=replicas NODES="1 3 5" REPS=3` with a local copy of `scripts/bench-cluster.sh` that passes
extra arguments to the replicas. n is nodes (n=3 is a master and 2 replicas). Summary (median and
three runs), then every raw row; the p99 column of the raw rows is the source of the p99 figures.

```
built distcache-server (ae28e21)
cpus: master/servers 0,1,4,5, replicas 0,1,4,5, client 2,3,6,7, apply 0
round 1 done
round 2 done
round 3 done
replicas  1      distcache      GET all nodes P16           1179245   runs 1089325/1179245/1223491
replicas  1      redis          GET all nodes P16           1096491   runs 1076813/1096491/1099707
replicas  1      distcache      SET P1                       145402   runs 145349/145402/159936
replicas  1      redis          SET P1                       133289   runs 133289/133289/133289
replicas  1      distcache      SET P16                     1142204   runs 1142204/1142204/1142857
replicas  1      redis          SET P16                      888494   runs 799360/888494/888494
replicas  3      distcache      GET all nodes P16           1455384   runs 1437218/1455384/1463140
replicas  3      redis          GET all nodes P16           2044573   runs 2039946/2044573/2271795
replicas  3      distcache      SET P1                       114220   runs 106638/114220/114253
replicas  3      redis          SET P1                       114253   runs 106638/114253/114253
replicas  3      distcache      SET P16                      444247   runs 420964/444247/444247
replicas  3      redis          SET P16                      665779   runs 614817/665779/666445
replicas  3      distcache      catch-up ms                       6   runs 6/6/7
replicas  3      redis          catch-up ms                       6   runs 6/6/6
replicas  5      distcache      GET all nodes P16           1369884   runs 1351370/1369884/1388383
replicas  5      redis          GET all nodes P16           2238741   runs 2210321/2238741/2351724
replicas  5      distcache      SET P1                        94096   runs 94096/94096/94096
replicas  5      redis          SET P1                       106638   runs 106610/106638/106638
replicas  5      distcache      SET P16                      275596   runs 275596/275596/275748
replicas  5      redis          SET P16                      399521   runs 399281/399521/420610
replicas  5      distcache      catch-up ms                      12   runs 12/12/12
replicas  5      redis          catch-up ms                      12   runs 12/12/14

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,145402,0.159,0.623
replicas,1,distcache,SET P16,1142204,0.471,3.135
replicas,1,distcache,GET all nodes P16,1089325,,1.839
replicas,1,redis,SET P1,133289,0.271,0.495
replicas,1,redis,SET P16,888494,0.807,1.247
replicas,1,redis,GET all nodes P16,1096491,,0.919
replicas,3,distcache,SET P1,114220,0.247,1.711
replicas,3,distcache,SET P16,444247,0.823,12.623
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1437218,,11.583
replicas,3,redis,SET P1,114253,0.343,0.663
replicas,3,redis,SET P16,614817,1.159,2.095
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2044573,,1.679
replicas,5,distcache,SET P1,94096,0.287,2.871
replicas,5,distcache,SET P16,275596,1.087,21.455
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1388383,,25.487
replicas,5,redis,SET P1,106610,0.383,0.735
replicas,5,redis,SET P16,399521,1.847,3.503
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2238741,,5.967
replicas,1,distcache,SET P1,159936,0.167,0.727
replicas,1,distcache,SET P16,1142204,0.487,3.071
replicas,1,distcache,GET all nodes P16,1179245,,1.687
replicas,1,redis,SET P1,133289,0.271,0.495
replicas,1,redis,SET P16,888494,0.855,1.255
replicas,1,redis,GET all nodes P16,1076813,,0.959
replicas,3,distcache,SET P1,106638,0.247,1.735
replicas,3,distcache,SET P16,444247,0.823,11.967
replicas,3,distcache,catch-up ms,7,,
replicas,3,distcache,GET all nodes P16,1463140,,11.919
replicas,3,redis,SET P1,114253,0.335,0.591
replicas,3,redis,SET P16,665779,1.119,1.831
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2271795,,1.631
replicas,5,distcache,SET P1,94096,0.295,3.143
replicas,5,distcache,SET P16,275596,1.087,19.071
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1351370,,25.343
replicas,5,redis,SET P1,106638,0.375,0.703
replicas,5,redis,SET P16,399281,1.759,3.239
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2351724,,4.863
replicas,1,distcache,SET P1,145349,0.159,0.631
replicas,1,distcache,SET P16,1142857,0.487,3.207
replicas,1,distcache,GET all nodes P16,1223491,,1.871
replicas,1,redis,SET P1,133289,0.279,0.479
replicas,1,redis,SET P16,799360,0.879,2.031
replicas,1,redis,GET all nodes P16,1099707,,0.927
replicas,3,distcache,SET P1,114253,0.247,1.423
replicas,3,distcache,SET P16,420964,0.847,11.903
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1455384,,12.327
replicas,3,redis,SET P1,106638,0.351,0.679
replicas,3,redis,SET P16,666445,1.127,2.015
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2039946,,1.679
replicas,5,distcache,SET P1,94096,0.287,2.735
replicas,5,distcache,SET P16,275748,1.047,21.215
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1369884,,26.383
replicas,5,redis,SET P1,106638,0.375,0.695
replicas,5,redis,SET P16,420610,1.727,3.287
replicas,5,redis,catch-up ms,14,,
replicas,5,redis,GET all nodes P16,2210321,,5.623
```

## Real replicas, replicas share the master's CPUs 0,1,4,5: new (ae28e21), `--replica-apply-workers 4` on the replicas

`SETUPS=replicas NODES="1 3 5" REPS=3` with a local copy of `scripts/bench-cluster.sh` that passes
extra arguments to the replicas. n is nodes (n=3 is a master and 2 replicas). Summary (median and
three runs), then every raw row; the p99 column of the raw rows is the source of the p99 figures.

```
built distcache-server (ae28e21)
cpus: master/servers 0,1,4,5, replicas 0,1,4,5, client 2,3,6,7, apply 0
replica args: --replica-apply-workers 4
round 1 done
round 2 done
round 3 done
replicas  1      distcache      GET all nodes P16           1077586   runs 1028807/1077586/1225490
replicas  1      redis          GET all nodes P16           1093294   runs 952986/1093294/1101322
replicas  1      distcache      SET P1                       133289   runs 133244/133289/154083
replicas  1      redis          SET P1                       123039   runs 114253/123039/133289
replicas  1      distcache      SET P16                     1142204   runs 999500/1142204/1142857
replicas  1      redis          SET P16                      888494   runs 726744/888494/888494
replicas  3      distcache      GET all nodes P16           1373705   runs 1262406/1373705/1448089
replicas  3      redis          GET all nodes P16           1988754   runs 1800198/1988754/2072645
replicas  3      distcache      SET P1                       106638   runs 106638/106638/106638
replicas  3      redis          SET P1                       106638   runs 106610/106638/114220
replicas  3      distcache      SET P16                      420787   runs 420787/420787/420875
replicas  3      redis          SET P16                      614817   runs 614817/614817/615006
replicas  3      distcache      catch-up ms                       6   runs 6/6/7
replicas  3      redis          catch-up ms                       6   runs 6/6/8
replicas  5      distcache      GET all nodes P16           1352334   runs 1248684/1352334/1360005
replicas  5      redis          GET all nodes P16           2361402   runs 1997465/2361402/2361652
replicas  5      distcache      SET P1                        94096   runs 94096/94096/94096
replicas  5      redis          SET P1                       106610   runs 94073/106610/106638
replicas  5      distcache      SET P16                      266383   runs 257832/266383/266418
replicas  5      redis          SET P16                      420345   runs 399281/420345/420433
replicas  5      distcache      catch-up ms                      15   runs 12/15/15
replicas  5      redis          catch-up ms                      12   runs 12/12/18

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,133289,0.183,0.703
replicas,1,distcache,SET P16,1142857,0.479,3.135
replicas,1,distcache,GET all nodes P16,1077586,,2.127
replicas,1,redis,SET P1,123039,0.287,0.591
replicas,1,redis,SET P16,888494,0.871,1.199
replicas,1,redis,GET all nodes P16,1101322,,0.919
replicas,3,distcache,SET P1,106638,0.255,1.959
replicas,3,distcache,SET P16,420875,0.855,12.815
replicas,3,distcache,catch-up ms,7,,
replicas,3,distcache,GET all nodes P16,1262406,,12.823
replicas,3,redis,SET P1,106610,0.335,0.631
replicas,3,redis,SET P16,614817,1.183,2.295
replicas,3,redis,catch-up ms,8,,
replicas,3,redis,GET all nodes P16,1800198,,4.015
replicas,5,distcache,SET P1,94096,0.295,2.871
replicas,5,distcache,SET P16,257832,1.231,20.703
replicas,5,distcache,catch-up ms,15,,
replicas,5,distcache,GET all nodes P16,1248684,,22.319
replicas,5,redis,SET P1,94073,0.423,0.839
replicas,5,redis,SET P16,399281,1.831,3.511
replicas,5,redis,catch-up ms,18,,
replicas,5,redis,GET all nodes P16,1997465,,6.599
replicas,1,distcache,SET P1,133244,0.207,1.175
replicas,1,distcache,SET P16,999500,0.479,4.151
replicas,1,distcache,GET all nodes P16,1028807,,2.351
replicas,1,redis,SET P1,114253,0.279,0.719
replicas,1,redis,SET P16,726744,0.919,2.031
replicas,1,redis,GET all nodes P16,952986,,1.559
replicas,3,distcache,SET P1,106638,0.247,1.679
replicas,3,distcache,SET P16,420787,0.863,13.263
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1373705,,11.599
replicas,3,redis,SET P1,106638,0.351,0.711
replicas,3,redis,SET P16,614817,1.151,2.071
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,1988754,,1.647
replicas,5,distcache,SET P1,94096,0.295,2.863
replicas,5,distcache,SET P16,266418,1.047,21.743
replicas,5,distcache,catch-up ms,12,,
replicas,5,distcache,GET all nodes P16,1352334,,24.511
replicas,5,redis,SET P1,106610,0.383,0.719
replicas,5,redis,SET P16,420433,1.855,3.295
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2361652,,4.999
replicas,1,distcache,SET P1,154083,0.159,0.567
replicas,1,distcache,SET P16,1142204,0.487,3.143
replicas,1,distcache,GET all nodes P16,1225490,,1.863
replicas,1,redis,SET P1,133289,0.271,0.511
replicas,1,redis,SET P16,888494,0.887,1.151
replicas,1,redis,GET all nodes P16,1093294,,0.919
replicas,3,distcache,SET P1,106638,0.247,1.367
replicas,3,distcache,SET P16,420787,0.863,11.911
replicas,3,distcache,catch-up ms,6,,
replicas,3,distcache,GET all nodes P16,1448089,,11.799
replicas,3,redis,SET P1,114220,0.343,0.567
replicas,3,redis,SET P16,615006,1.215,2.103
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2072645,,1.695
replicas,5,distcache,SET P1,94096,0.295,3.031
replicas,5,distcache,SET P16,266383,1.087,21.151
replicas,5,distcache,catch-up ms,15,,
replicas,5,distcache,GET all nodes P16,1360005,,25.375
replicas,5,redis,SET P1,106638,0.375,0.719
replicas,5,redis,SET P16,420345,1.719,3.103
replicas,5,redis,catch-up ms,12,,
replicas,5,redis,GET all nodes P16,2361402,,4.839
```

## Real replicas, master on CPUs 0,4, replicas on 1,5: old (1bcde0a)

`SETUPS=replicas NODES="1 3 5" REPS=3` with a local copy of `scripts/bench-cluster.sh` that passes
extra arguments to the replicas. n is nodes (n=3 is a master and 2 replicas). Summary (median and
three runs), then every raw row; the p99 column of the raw rows is the source of the p99 figures.

```
built distcache-server (1bcde0a)
cpus: master/servers 0,4, replicas 1,5, client 2,3,6,7, apply 0
round 1 done
round 2 done
round 3 done
replicas  1      distcache      GET all nodes P16            728509   runs 710900/728509/730638
replicas  1      redis          GET all nodes P16           1087745   runs 1046755/1087745/1103753
replicas  1      distcache      SET P1                       106638   runs 106638/106638/106638
replicas  1      redis          SET P1                       133289   runs 122888/133289/145402
replicas  1      distcache      SET P16                      533191   runs 533191/533191/533333
replicas  1      redis          SET P16                      888494   runs 888099/888494/888494
replicas  3      distcache      GET all nodes P16           1428781   runs 1418559/1428781/1433401
replicas  3      redis          GET all nodes P16           1996981   runs 1951939/1996981/2042940
replicas  3      distcache      SET P1                        84193   runs 84193/84193/84211
replicas  3      redis          SET P1                       114253   runs 114253/114253/123039
replicas  3      distcache      SET P16                      499875   runs 499875/499875/499875
replicas  3      redis          SET P16                      666222   runs 666001/666222/666222
replicas  3      distcache      catch-up ms                    3391   runs 3379/3391/3392
replicas  3      redis          catch-up ms                       7   runs 6/7/11
replicas  5      distcache      GET all nodes P16           1375432   runs 1266641/1375432/1424996
replicas  5      redis          GET all nodes P16           2118660   runs 2106269/2118660/2132899
replicas  5      distcache      SET P1                        79984   runs 79984/79984/79984
replicas  5      redis          SET P1                       106638   runs 106638/106638/114253
replicas  5      distcache      SET P16                      499750   runs 499750/499750/499875
replicas  5      redis          SET P16                      614817   runs 614817/614817/666222
replicas  5      distcache      catch-up ms                   11533   runs 11373/11533/11637
replicas  5      redis          catch-up ms                    2326   runs 2324/2326/2567

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,106638,0.311,1.167
replicas,1,distcache,SET P16,533333,1.167,6.255
replicas,1,distcache,GET all nodes P16,730638,,4.391
replicas,1,redis,SET P1,122888,0.255,0.455
replicas,1,redis,SET P16,888494,0.839,1.135
replicas,1,redis,GET all nodes P16,1046755,,1.175
replicas,3,distcache,SET P1,84211,0.487,1.543
replicas,3,distcache,SET P16,499875,1.271,6.495
replicas,3,distcache,catch-up ms,3379,,
replicas,3,distcache,GET all nodes P16,1418559,,11.167
replicas,3,redis,SET P1,114253,0.303,0.583
replicas,3,redis,SET P16,666222,1.135,1.583
replicas,3,redis,catch-up ms,11,,
replicas,3,redis,GET all nodes P16,1996981,,1.711
replicas,5,distcache,SET P1,79984,0.519,1.687
replicas,5,distcache,SET P16,499750,1.271,6.455
replicas,5,distcache,catch-up ms,11637,,
replicas,5,distcache,GET all nodes P16,1266641,,23.119
replicas,5,redis,SET P1,114253,0.327,0.679
replicas,5,redis,SET P16,614817,1.167,2.823
replicas,5,redis,catch-up ms,2326,,
replicas,5,redis,GET all nodes P16,2132899,,6.951
replicas,1,distcache,SET P1,106638,0.343,1.135
replicas,1,distcache,SET P16,533191,1.151,6.279
replicas,1,distcache,GET all nodes P16,728509,,4.247
replicas,1,redis,SET P1,133289,0.271,0.471
replicas,1,redis,SET P16,888494,0.839,1.127
replicas,1,redis,GET all nodes P16,1087745,,0.983
replicas,3,distcache,SET P1,84193,0.487,1.527
replicas,3,distcache,SET P16,499875,1.279,6.463
replicas,3,distcache,catch-up ms,3391,,
replicas,3,distcache,GET all nodes P16,1433401,,11.295
replicas,3,redis,SET P1,114253,0.311,0.655
replicas,3,redis,SET P16,666001,1.151,1.535
replicas,3,redis,catch-up ms,7,,
replicas,3,redis,GET all nodes P16,1951939,,2.447
replicas,5,distcache,SET P1,79984,0.519,1.599
replicas,5,distcache,SET P16,499750,1.263,6.135
replicas,5,distcache,catch-up ms,11373,,
replicas,5,distcache,GET all nodes P16,1375432,,24.639
replicas,5,redis,SET P1,106638,0.327,0.791
replicas,5,redis,SET P16,614817,1.191,2.823
replicas,5,redis,catch-up ms,2324,,
replicas,5,redis,GET all nodes P16,2106269,,7.215
replicas,1,distcache,SET P1,106638,0.319,1.071
replicas,1,distcache,SET P16,533191,1.151,6.255
replicas,1,distcache,GET all nodes P16,710900,,4.671
replicas,1,redis,SET P1,145402,0.279,0.479
replicas,1,redis,SET P16,888099,0.871,1.207
replicas,1,redis,GET all nodes P16,1103753,,0.919
replicas,3,distcache,SET P1,84193,0.487,1.527
replicas,3,distcache,SET P16,499875,1.279,6.463
replicas,3,distcache,catch-up ms,3392,,
replicas,3,distcache,GET all nodes P16,1428781,,11.071
replicas,3,redis,SET P1,123039,0.303,0.559
replicas,3,redis,SET P16,666222,1.103,1.647
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2042940,,1.695
replicas,5,distcache,SET P1,79984,0.519,1.607
replicas,5,distcache,SET P16,499875,1.255,6.111
replicas,5,distcache,catch-up ms,11533,,
replicas,5,distcache,GET all nodes P16,1424996,,24.911
replicas,5,redis,SET P1,106638,0.335,0.719
replicas,5,redis,SET P16,666222,1.151,1.783
replicas,5,redis,catch-up ms,2567,,
replicas,5,redis,GET all nodes P16,2118660,,7.447
```

## Real replicas, master on CPUs 0,4, replicas on 1,5: new (ae28e21), `--replica-apply-workers 1`

`SETUPS=replicas NODES="1 3 5" REPS=3` with a local copy of `scripts/bench-cluster.sh` that passes
extra arguments to the replicas. n is nodes (n=3 is a master and 2 replicas). Summary (median and
three runs), then every raw row; the p99 column of the raw rows is the source of the p99 figures.

```
built distcache-server (ae28e21)
cpus: master/servers 0,4, replicas 1,5, client 2,3,6,7, apply 0
round 1 done
round 2 done
round 3 done
replicas  1      distcache      GET all nodes P16            766871   runs 761808/766871/770416
replicas  1      redis          GET all nodes P16           1103753   runs 1084599/1103753/1105380
replicas  1      distcache      SET P1                       106638   runs 106638/106638/106638
replicas  1      redis          SET P1                       133289   runs 133289/133289/133289
replicas  1      distcache      SET P16                      571265   runs 571102/571265/571265
replicas  1      redis          SET P16                      799680   runs 799360/799680/888494
replicas  3      distcache      GET all nodes P16           1444063   runs 1431790/1444063/1466460
replicas  3      redis          GET all nodes P16           2083883   runs 2013127/2083883/2095667
replicas  3      distcache      SET P1                        84193   runs 84193/84193/84211
replicas  3      redis          SET P1                       114220   runs 106638/114220/114253
replicas  3      distcache      SET P16                      470478   runs 444346/470478/470478
replicas  3      redis          SET P16                      666001   runs 570613/666001/666222
replicas  3      distcache      catch-up ms                     252   runs 7/252/291
replicas  3      redis          catch-up ms                       8   runs 6/8/8
replicas  5      distcache      GET all nodes P16           1465885   runs 1436593/1465885/1471738
replicas  5      redis          GET all nodes P16           2128715   runs 2120519/2128715/2150841
replicas  5      distcache      SET P1                        79984   runs 79984/79984/80000
replicas  5      redis          SET P1                       114253   runs 114253/114253/114253
replicas  5      distcache      SET P16                      499875   runs 499875/499875/533191
replicas  5      redis          SET P16                      666001   runs 571102/666001/666222
replicas  5      distcache      catch-up ms                    5273   runs 5255/5273/5534
replicas  5      redis          catch-up ms                    2521   runs 2043/2521/2575

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,106638,0.295,1.079
replicas,1,distcache,SET P16,571102,1.079,5.791
replicas,1,distcache,GET all nodes P16,770416,,3.871
replicas,1,redis,SET P1,133289,0.263,0.479
replicas,1,redis,SET P16,888494,0.863,1.151
replicas,1,redis,GET all nodes P16,1084599,,0.935
replicas,3,distcache,SET P1,84193,0.495,1.551
replicas,3,distcache,SET P16,470478,1.375,7.135
replicas,3,distcache,catch-up ms,291,,
replicas,3,distcache,GET all nodes P16,1466460,,10.015
replicas,3,redis,SET P1,106638,0.327,0.687
replicas,3,redis,SET P16,666222,1.183,1.759
replicas,3,redis,catch-up ms,8,,
replicas,3,redis,GET all nodes P16,2083883,,1.655
replicas,5,distcache,SET P1,79984,0.527,1.639
replicas,5,distcache,SET P16,499875,1.247,6.199
replicas,5,distcache,catch-up ms,5255,,
replicas,5,distcache,GET all nodes P16,1471738,,21.807
replicas,5,redis,SET P1,114253,0.327,0.655
replicas,5,redis,SET P16,666001,1.159,1.855
replicas,5,redis,catch-up ms,2575,,
replicas,5,redis,GET all nodes P16,2120519,,7.431
replicas,1,distcache,SET P1,106638,0.303,1.127
replicas,1,distcache,SET P16,571265,1.071,5.639
replicas,1,distcache,GET all nodes P16,761808,,3.911
replicas,1,redis,SET P1,133289,0.271,0.455
replicas,1,redis,SET P16,799680,0.855,1.655
replicas,1,redis,GET all nodes P16,1105380,,0.919
replicas,3,distcache,SET P1,84193,0.495,1.559
replicas,3,distcache,SET P16,444346,1.391,7.223
replicas,3,distcache,catch-up ms,7,,
replicas,3,distcache,GET all nodes P16,1431790,,11.071
replicas,3,redis,SET P1,114253,0.319,0.711
replicas,3,redis,SET P16,570613,1.239,2.911
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2095667,,1.671
replicas,5,distcache,SET P1,79984,0.527,1.655
replicas,5,distcache,SET P16,533191,1.239,6.095
replicas,5,distcache,catch-up ms,5534,,
replicas,5,distcache,GET all nodes P16,1436593,,22.767
replicas,5,redis,SET P1,114253,0.319,0.639
replicas,5,redis,SET P16,571102,1.215,2.919
replicas,5,redis,catch-up ms,2043,,
replicas,5,redis,GET all nodes P16,2128715,,7.479
replicas,1,distcache,SET P1,106638,0.303,1.135
replicas,1,distcache,SET P16,571265,1.079,5.791
replicas,1,distcache,GET all nodes P16,766871,,3.871
replicas,1,redis,SET P1,133289,0.271,0.487
replicas,1,redis,SET P16,799360,0.871,1.159
replicas,1,redis,GET all nodes P16,1103753,,0.935
replicas,3,distcache,SET P1,84211,0.495,1.559
replicas,3,distcache,SET P16,470478,1.383,7.039
replicas,3,distcache,catch-up ms,252,,
replicas,3,distcache,GET all nodes P16,1444063,,10.927
replicas,3,redis,SET P1,114220,0.295,0.551
replicas,3,redis,SET P16,666001,1.111,1.663
replicas,3,redis,catch-up ms,8,,
replicas,3,redis,GET all nodes P16,2013127,,4.343
replicas,5,distcache,SET P1,80000,0.527,1.655
replicas,5,distcache,SET P16,499875,1.263,6.335
replicas,5,distcache,catch-up ms,5273,,
replicas,5,distcache,GET all nodes P16,1465885,,22.159
replicas,5,redis,SET P1,114253,0.319,0.607
replicas,5,redis,SET P16,666222,1.127,1.759
replicas,5,redis,catch-up ms,2521,,
replicas,5,redis,GET all nodes P16,2150841,,7.503
```

## Real replicas, master on CPUs 0,4, replicas on 1,5: new (ae28e21), `--replica-apply-workers 4` on the replicas

`SETUPS=replicas NODES="1 3 5" REPS=3` with a local copy of `scripts/bench-cluster.sh` that passes
extra arguments to the replicas. n is nodes (n=3 is a master and 2 replicas). Summary (median and
three runs), then every raw row; the p99 column of the raw rows is the source of the p99 figures.

```
built distcache-server (ae28e21)
cpus: master/servers 0,4, replicas 1,5, client 2,3,6,7, apply 0
replica args: --replica-apply-workers 4
round 1 done
round 2 done
round 3 done
replicas  1      distcache      GET all nodes P16            762583   runs 692201/762583/773994
replicas  1      redis          GET all nodes P16           1104566   runs 1081471/1104566/1104566
replicas  1      distcache      SET P1                       106638   runs 106638/106638/106638
replicas  1      redis          SET P1                       133289   runs 114220/133289/133289
replicas  1      distcache      SET P16                      600420   runs 571265/600420/615195
replicas  1      redis          SET P16                      799680   runs 799360/799680/888494
replicas  3      distcache      GET all nodes P16           1479547   runs 1476913/1479547/1485688
replicas  3      redis          GET all nodes P16           2043895   runs 2019984/2043895/2103348
replicas  3      distcache      SET P1                        79984   runs 79968/79984/84211
replicas  3      redis          SET P1                       123039   runs 123039/123039/123039
replicas  3      distcache      SET P16                      470478   runs 470367/470478/470478
replicas  3      redis          SET P16                      666001   runs 666001/666001/666222
replicas  3      distcache      catch-up ms                     521   runs 492/521/546
replicas  3      redis          catch-up ms                       6   runs 6/6/7
replicas  5      distcache      GET all nodes P16           1445682   runs 1240436/1445682/1448151
replicas  5      redis          GET all nodes P16           2100815   runs 1956077/2100815/2103471
replicas  5      distcache      SET P1                        80000   runs 79984/80000/81699
replicas  5      redis          SET P1                       114253   runs 99950/114253/114253
replicas  5      distcache      SET P16                      499875   runs 470478/499875/499875
replicas  5      redis          SET P16                      614817   runs 614817/614817/666222
replicas  5      distcache      catch-up ms                    6022   runs 5898/6022/6053
replicas  5      redis          catch-up ms                    2312   runs 2236/2312/2593

raw: setup,nodes,kind,test,rps,p50_ms,p99_ms
replicas,1,distcache,SET P1,106638,0.295,1.111
replicas,1,distcache,SET P16,615195,1.071,5.679
replicas,1,distcache,GET all nodes P16,773994,,3.727
replicas,1,redis,SET P1,133289,0.271,0.495
replicas,1,redis,SET P16,888494,0.879,1.263
replicas,1,redis,GET all nodes P16,1104566,,0.911
replicas,3,distcache,SET P1,84211,0.503,1.583
replicas,3,distcache,SET P16,470478,1.311,6.791
replicas,3,distcache,catch-up ms,546,,
replicas,3,distcache,GET all nodes P16,1476913,,10.919
replicas,3,redis,SET P1,123039,0.319,0.567
replicas,3,redis,SET P16,666222,1.143,1.623
replicas,3,redis,catch-up ms,7,,
replicas,3,redis,GET all nodes P16,2019984,,1.679
replicas,5,distcache,SET P1,80000,0.527,1.639
replicas,5,distcache,SET P16,499875,1.263,6.311
replicas,5,distcache,catch-up ms,5898,,
replicas,5,distcache,GET all nodes P16,1445682,,24.143
replicas,5,redis,SET P1,114253,0.327,0.631
replicas,5,redis,SET P16,666222,1.167,1.727
replicas,5,redis,catch-up ms,2593,,
replicas,5,redis,GET all nodes P16,2103471,,7.295
replicas,1,distcache,SET P1,106638,0.303,1.111
replicas,1,distcache,SET P16,600420,1.087,5.879
replicas,1,distcache,GET all nodes P16,762583,,3.743
replicas,1,redis,SET P1,133289,0.295,0.511
replicas,1,redis,SET P16,799360,0.887,1.839
replicas,1,redis,GET all nodes P16,1081471,,0.967
replicas,3,distcache,SET P1,79968,0.479,1.999
replicas,3,distcache,SET P16,470367,1.335,6.855
replicas,3,distcache,catch-up ms,521,,
replicas,3,distcache,GET all nodes P16,1479547,,10.591
replicas,3,redis,SET P1,123039,0.303,0.535
replicas,3,redis,SET P16,666001,1.135,1.575
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2043895,,2.391
replicas,5,distcache,SET P1,79984,0.535,1.639
replicas,5,distcache,SET P16,470478,1.279,7.055
replicas,5,distcache,catch-up ms,6022,,
replicas,5,distcache,GET all nodes P16,1240436,,22.975
replicas,5,redis,SET P1,99950,0.335,0.871
replicas,5,redis,SET P16,614817,1.175,2.767
replicas,5,redis,catch-up ms,2312,,
replicas,5,redis,GET all nodes P16,2100815,,7.335
replicas,1,distcache,SET P1,106638,0.311,1.135
replicas,1,distcache,SET P16,571265,1.079,5.615
replicas,1,distcache,GET all nodes P16,692201,,5.383
replicas,1,redis,SET P1,114220,0.263,0.623
replicas,1,redis,SET P16,799680,0.903,1.871
replicas,1,redis,GET all nodes P16,1104566,,0.935
replicas,3,distcache,SET P1,79984,0.471,2.511
replicas,3,distcache,SET P16,470478,1.327,6.887
replicas,3,distcache,catch-up ms,492,,
replicas,3,distcache,GET all nodes P16,1485688,,11.359
replicas,3,redis,SET P1,123039,0.319,0.599
replicas,3,redis,SET P16,666001,1.127,1.799
replicas,3,redis,catch-up ms,6,,
replicas,3,redis,GET all nodes P16,2103348,,1.671
replicas,5,distcache,SET P1,81699,0.527,1.639
replicas,5,distcache,SET P16,499875,1.247,6.255
replicas,5,distcache,catch-up ms,6053,,
replicas,5,distcache,GET all nodes P16,1448151,,23.151
replicas,5,redis,SET P1,114253,0.335,0.655
replicas,5,redis,SET P16,614817,1.151,2.111
replicas,5,redis,catch-up ms,2236,,
replicas,5,redis,GET all nodes P16,1956077,,7.527
```

## Null replicas, long bursts (n=10,000,000): old (1bcde0a)

`redis-benchmark -t set -n 10000000 -r 100000 -c 50 -P 16 --threads 2` against the master, with
0, 1 or 4 null replicas from `distcache-bench --null-replica`. Columns: null, replicas, round, rps,
p99 ms, master CPU microseconds during the run, master CPU microseconds per SET. The last line is
the profiled 4-replica run (rps, p99 ms).

```
null,0,1,1080964,3.391,36185815,3.619
null,1,1,930146,4.151,42182951,4.218
null,4,1,850919,4.351,45492152,4.549
null,0,2,1080847,3.359,36033844,3.603
null,1,2,930146,4.079,42111506,4.211
null,4,2,869414,4.183,45395390,4.540
null,0,3,1080964,3.391,36594051,3.659
null,1,3,930146,3.855,42046109,4.205
null,4,3,850774,4.391,45241301,4.524
profiled: 869414,4.191
```

## Null replicas, long bursts (n=10,000,000): new (ae28e21)

`redis-benchmark -t set -n 10000000 -r 100000 -c 50 -P 16 --threads 2` against the master, with
0, 1 or 4 null replicas from `distcache-bench --null-replica`. Columns: null, replicas, round, rps,
p99 ms, master CPU microseconds during the run, master CPU microseconds per SET. The last line is
the profiled 4-replica run (rps, p99 ms).

```
null,0,1,1142596,3.159,33676483,3.368
null,1,1,952290,3.759,40747085,4.075
null,4,1,909008,3.895,43603071,4.360
null,0,2,1142726,3.199,33662960,3.366
null,1,2,975515,3.727,40481032,4.048
null,4,2,888810,4.007,43565186,4.357
null,0,3,1176332,3.023,33718933,3.372
null,1,3,974849,3.599,40530714,4.053
null,4,3,888810,3.943,43694763,4.369
profiled: 888810,4.063
```

## Null replicas, long bursts (n=10,000,000): fixed (2ba3dcf)

`redis-benchmark -t set -n 10000000 -r 100000 -c 50 -P 16 --threads 2` against the master, with
0, 1 or 4 null replicas from `distcache-bench --null-replica`. Columns: null, replicas, round, rps,
p99 ms, master CPU microseconds during the run, master CPU microseconds per SET. The last line is
the profiled 4-replica run (rps, p99 ms).
The first line is `uptime` on the host before the runs. All ten runs used the
binary described in the next block; the script sets `DC_PPROF=1` only for the
profiled run. For the old and new runs above, the profile files are empty
(0 bytes), so no profile of those builds exists from this session.

```
 15:53:25 up 5 days,  2:16,  2 users,  load average: 3.41, 5.19, 4.82
null,0,1,1176332,2.991,33399590,3.340
null,1,1,975419,3.599,40467638,4.047
null,4,1,888731,3.815,43905438,4.391
null,0,2,1176332,2.999,33670655,3.367
null,1,2,975419,3.695,40466406,4.047
null,4,2,908926,3.863,43572556,4.357
null,0,3,1176332,3.055,33402591,3.340
null,1,3,975419,3.695,40467421,4.047
null,4,3,909008,3.839,43078373,4.308
profiled: 908926,3.903
```

## Profiles of the profiled 4-null-replica run, fixed (2ba3dcf)

The profiled binary is 2ba3dcf plus a local profiling hook (`DC_PPROF`, not committed;
`go version -m` reports `vcs.modified=true`). The CPU profile covers 5 s taken 3 s into the
burst. The mutex profile was fetched right after it from `/debug/pprof/mutex` without a
`seconds` argument, so it covers the whole life of the process up to that point, not only the 5 s.
The mutex sampling fraction the hook sets is not recorded in these files. Profiles read with
`go tool pprof` and the profiled binary, from the replica-phase2 worktree.

`go tool pprof -top` of cpu4.pb.gz (first 35 lines):

```
File: distcache-server
Build ID: 48f95ba7c936048ff52b685e9efa195db46344ae
Type: cpu
Time: 2026-12-08 21:55:06 +06
Duration: 5s, Total samples = 19.91s (398.10%)
Showing nodes accounting for 12.42s, 62.38% of 19.91s total
Dropped 250 nodes (cum <= 0.10s)
Showing top 25 nodes out of 145
      flat  flat%   sum%        cum   cum%
     5.44s 27.32% 27.32%      5.44s 27.32%  internal/runtime/syscall/linux.Syscall6
     0.66s  3.31% 30.64%      1.29s  6.48%  runtime.tryDeferToSpanScan
     0.54s  2.71% 33.35%      9.05s 45.45%  github.com/rabbicse/distcache/src/internal/server.(*Server).call
     0.51s  2.56% 35.91%      1.60s  8.04%  runtime.mapaccess2_faststr
     0.48s  2.41% 38.32%      0.48s  2.41%  runtime.spanClass.sizeclass (inline)
     0.46s  2.31% 40.63%      0.46s  2.31%  internal/runtime/maps.ctrlGroup.matchH2 (inline)
     0.40s  2.01% 42.64%      0.40s  2.01%  memeqbody
     0.30s  1.51% 44.15%      0.70s  3.52%  runtime.scanObjectsSmall
     0.30s  1.51% 45.66%      0.30s  1.51%  time.runtimeNow
     0.29s  1.46% 47.11%      0.29s  1.46%  internal/runtime/maps.memHashAES
     0.27s  1.36% 48.47%      1.99s  9.99%  github.com/rabbicse/distcache/src/internal/resp.(*Reader).readBuffered
     0.26s  1.31% 49.77%      0.51s  2.56%  github.com/rabbicse/distcache/src/internal/storage.(*Keyspace).NewEntry
     0.26s  1.31% 51.08%      0.26s  1.31%  runtime.nanotime (inline)
     0.25s  1.26% 52.34%      0.25s  1.26%  sync/atomic.(*Int32).Add (inline)
     0.22s  1.10% 53.44%      0.46s  2.31%  github.com/rabbicse/distcache/src/internal/resp.lineInt
     0.22s  1.10% 54.55%      2.02s 10.15%  github.com/rabbicse/distcache/src/internal/server.(*propagator).propagate
     0.21s  1.05% 55.60%      0.21s  1.05%  runtime.memmove
     0.19s  0.95% 56.55%      0.19s  0.95%  sync/atomic.(*Bool).Load (inline)
     0.17s  0.85% 57.41%      0.45s  2.26%  github.com/rabbicse/distcache/src/internal/resp.AppendCommand
     0.17s  0.85% 58.26%      0.54s  2.71%  github.com/rabbicse/distcache/src/internal/resp.shareArgs
     0.17s  0.85% 59.12%      4.18s 20.99%  github.com/rabbicse/distcache/src/internal/server.(*Server).runHandler
     0.17s  0.85% 59.97%      0.81s  4.07%  runtime.makeslice
     0.16s   0.8% 60.77%     16.26s 81.67%  github.com/rabbicse/distcache/src/internal/server.(*Server).serveClient
     0.16s   0.8% 61.58%      0.27s  1.36%  github.com/rabbicse/distcache/src/internal/server.(*replStream).append
     0.16s   0.8% 62.38%      0.16s   0.8%  github.com/rabbicse/distcache/src/internal/storage.(*DB).IsExpired (inline)
```

`go tool pprof -top -cum` of cpu4.pb.gz (first 55 lines):

```
File: distcache-server
Build ID: 48f95ba7c936048ff52b685e9efa195db46344ae
Type: cpu
Time: 2026-12-08 21:55:06 +06
Duration: 5s, Total samples = 19.91s (398.10%)
Showing nodes accounting for 8.72s, 43.80% of 19.91s total
Dropped 250 nodes (cum <= 0.10s)
Showing top 45 nodes out of 145
      flat  flat%   sum%        cum   cum%
         0     0%     0%     16.26s 81.67%  github.com/rabbicse/distcache/src/internal/server.(*Server).acceptLoop.func1
     0.16s   0.8%   0.8%     16.26s 81.67%  github.com/rabbicse/distcache/src/internal/server.(*Server).serveClient
     0.04s   0.2%  1.00%      9.36s 47.01%  github.com/rabbicse/distcache/src/internal/server.(*Server).processCommand
     0.54s  2.71%  3.72%      9.05s 45.45%  github.com/rabbicse/distcache/src/internal/server.(*Server).call
     0.02s   0.1%  3.82%      6.86s 34.46%  github.com/rabbicse/distcache/src/internal/storage.(*Keyspace).Combine
     0.03s  0.15%  3.97%      6.61s 33.20%  github.com/rabbicse/distcache/src/internal/storage.runOp
         0     0%  3.97%      6.52s 32.75%  github.com/rabbicse/distcache/src/internal/server.(*Ctx).RunLocked
     0.01s  0.05%  4.02%      5.53s 27.77%  syscall.Syscall
     5.44s 27.32% 31.34%      5.44s 27.32%  internal/runtime/syscall/linux.Syscall6
     0.04s   0.2% 31.54%      5.42s 27.22%  syscall.RawSyscall6
     0.17s  0.85% 32.40%      4.18s 20.99%  github.com/rabbicse/distcache/src/internal/server.(*Server).runHandler
         0     0% 32.40%      4.07s 20.44%  internal/poll.ignoringEINTRIO (inline)
     0.06s   0.3% 32.70%      3.54s 17.78%  github.com/rabbicse/distcache/src/internal/server.(*Server).invokeHandler
     0.06s   0.3% 33.00%      3.45s 17.33%  github.com/rabbicse/distcache/src/internal/server.cmdSet
     0.01s  0.05% 33.05%      3.30s 16.57%  github.com/rabbicse/distcache/src/internal/server.(*Server).flushBatch
         0     0% 33.05%      3.29s 16.52%  github.com/rabbicse/distcache/src/internal/resp.(*Writer).Flush
         0     0% 33.05%      3.29s 16.52%  github.com/rabbicse/distcache/src/internal/server.(*Client).flush (inline)
     0.01s  0.05% 33.10%      3.28s 16.47%  github.com/rabbicse/distcache/src/internal/resp.(*Writer).flushOpen
         0     0% 33.10%      3.25s 16.32%  github.com/rabbicse/distcache/src/internal/resp.(*Writer).FlushLocked
     0.02s   0.1% 33.20%      3.23s 16.22%  github.com/rabbicse/distcache/src/internal/server.(*countingWriter).Write
         0     0% 33.20%      3.21s 16.12%  github.com/rabbicse/distcache/src/internal/resp.(*Reader).ReadCommand
     0.01s  0.05% 33.25%      3.21s 16.12%  net.(*conn).Write
     0.01s  0.05% 33.30%      3.20s 16.07%  net.(*netFD).Write
     0.07s  0.35% 33.65%      3.19s 16.02%  internal/poll.(*FD).Write
     0.02s   0.1% 33.75%      3.08s 15.47%  syscall.Write (inline)
         0     0% 33.75%      3.06s 15.37%  syscall.write
     0.01s  0.05% 33.80%      2.29s 11.50%  runtime.systemstack
     0.04s   0.2% 34.00%      2.10s 10.55%  github.com/rabbicse/distcache/src/internal/server.(*Server).flushUnit
     0.22s  1.10% 35.11%      2.02s 10.15%  github.com/rabbicse/distcache/src/internal/server.(*propagator).propagate
     0.27s  1.36% 36.46%      1.99s  9.99%  github.com/rabbicse/distcache/src/internal/resp.(*Reader).readBuffered
     0.03s  0.15% 36.61%      1.84s  9.24%  github.com/rabbicse/distcache/src/internal/server.(*Ctx).Lookup
     0.11s  0.55% 37.17%      1.81s  9.09%  github.com/rabbicse/distcache/src/internal/storage.(*DB).Lookup
     0.02s   0.1% 37.27%      1.79s  8.99%  github.com/rabbicse/distcache/src/internal/server.(*replicaConn).writeLoop
     0.02s   0.1% 37.37%      1.62s  8.14%  runtime.mapaccess1_faststr
     0.01s  0.05% 37.42%      1.61s  8.09%  net.(*Buffers).WriteTo
         0     0% 37.42%      1.60s  8.04%  internal/poll.(*FD).Writev
         0     0% 37.42%      1.60s  8.04%  net.(*conn).writeBuffers
         0     0% 37.42%      1.60s  8.04%  net.(*netFD).writeBuffers
     0.51s  2.56% 39.98%      1.60s  8.04%  runtime.mapaccess2_faststr
         0     0% 39.98%      1.54s  7.73%  internal/poll.writev
     0.09s  0.45% 40.43%      1.31s  6.58%  bufio.(*Reader).Peek
     0.66s  3.31% 43.75%      1.29s  6.48%  runtime.tryDeferToSpanScan
     0.01s  0.05% 43.80%      1.22s  6.13%  bufio.(*Reader).fill
         0     0% 43.80%      1.21s  6.08%  runtime.gcBgMarkWorker
         0     0% 43.80%      1.21s  6.08%  runtime.gcBgMarkWorker.func2
```

`go tool pprof -top -cum` of mutex4.pb.gz:

```
File: distcache-server
Build ID: 48f95ba7c936048ff52b685e9efa195db46344ae
Type: delay
Time: 2026-12-08 21:55:11 +06
Showing nodes accounting for 1061.99ms, 100% of 1061.99ms total
Dropped 121 nodes (cum <= 5.31ms)
      flat  flat%   sum%        cum   cum%
         0     0%     0%  1051.03ms 98.97%  github.com/rabbicse/distcache/src/internal/server.(*Server).acceptLoop.func1
         0     0%     0%  1051.03ms 98.97%  github.com/rabbicse/distcache/src/internal/server.(*Server).serveClient
         0     0%     0%  1045.49ms 98.45%  github.com/rabbicse/distcache/src/internal/server.(*Server).call
         0     0%     0%  1045.49ms 98.45%  github.com/rabbicse/distcache/src/internal/server.(*Server).processCommand
         0     0%     0%  1045.46ms 98.44%  github.com/rabbicse/distcache/src/internal/storage.(*Keyspace).Combine
 1045.16ms 98.42% 98.42%  1045.16ms 98.42%  sync.(*Mutex).Unlock (inline)
         0     0% 98.42%   746.13ms 70.26%  sync.(*RWMutex).Unlock
         0     0% 98.42%   299.33ms 28.19%  github.com/rabbicse/distcache/src/internal/server.(*Ctx).RunLocked
         0     0% 98.42%   299.33ms 28.19%  github.com/rabbicse/distcache/src/internal/storage.runOp
         0     0% 98.42%   299.03ms 28.16%  github.com/rabbicse/distcache/src/internal/server.(*Server).flushUnit
         0     0% 98.42%   299.03ms 28.16%  github.com/rabbicse/distcache/src/internal/server.(*propagator).propagate
         0     0% 98.42%   286.51ms 26.98%  github.com/rabbicse/distcache/src/internal/server.(*propagator).unlock
   16.82ms  1.58%   100%    16.82ms  1.58%  runtime.unlock (inline)
         0     0%   100%    12.48ms  1.17%  github.com/rabbicse/distcache/src/internal/server.(*propagator).tryDrain
         0     0%   100%     8.92ms  0.84%  runtime.systemstack
```

## Replica apply probe (T5): old (1bcde0a) against new (ae28e21)

`SETUPS=apply REPS=1 scripts/bench-cluster.sh`, 3 rounds, variants alternating. `APPLY_CPU=0`
for old1 and new1; `APPLY_CPU=0,1,4,5` for old4, new4w1 and new4w4; new4w4 adds
`APPLY_ARGS="--replica-apply-workers 4"`. `SET`s applied per second by one replica.

```
== old1 round 1
apply     1      distcache      replica-apply SET         533394.94   runs 533394.94
apply     1      redis          replica-apply SET        1491327.72   runs 1491327.72
apply,1,distcache,replica-apply SET,533394.94,,
apply,1,redis,replica-apply SET,1491327.72,,
== new1 round 1
apply     1      distcache      replica-apply SET         889141.83   runs 889141.83
apply     1      redis          replica-apply SET        1477202.96   runs 1477202.96
apply,1,distcache,replica-apply SET,889141.83,,
apply,1,redis,replica-apply SET,1477202.96,,
== old4 round 1
apply     1      distcache      replica-apply SET         579763.38   runs 579763.38
apply     1      redis          replica-apply SET        1486584.75   runs 1486584.75
apply,1,distcache,replica-apply SET,579763.38,,
apply,1,redis,replica-apply SET,1486584.75,,
== new4w1 round 1
apply     1      distcache      replica-apply SET        1029588.70   runs 1029588.70
apply     1      redis          replica-apply SET        1462621.48   runs 1462621.48
apply,1,distcache,replica-apply SET,1029588.70,,
apply,1,redis,replica-apply SET,1462621.48,,
== new4w4 round 1
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1477418.68   runs 1477418.68
apply     1      redis          replica-apply SET        1459897.45   runs 1459897.45
apply,1,distcache,replica-apply SET,1477418.68,,
apply,1,redis,replica-apply SET,1459897.45,,
== old1 round 2
apply     1      distcache      replica-apply SET         530631.18   runs 530631.18
apply     1      redis          replica-apply SET        1503637.68   runs 1503637.68
apply,1,distcache,replica-apply SET,530631.18,,
apply,1,redis,replica-apply SET,1503637.68,,
== new1 round 2
apply     1      distcache      replica-apply SET         827166.03   runs 827166.03
apply     1      redis          replica-apply SET        1474346.94   runs 1474346.94
apply,1,distcache,replica-apply SET,827166.03,,
apply,1,redis,replica-apply SET,1474346.94,,
== old4 round 2
apply     1      distcache      replica-apply SET         585076.61   runs 585076.61
apply     1      redis          replica-apply SET        1504331.49   runs 1504331.49
apply,1,distcache,replica-apply SET,585076.61,,
apply,1,redis,replica-apply SET,1504331.49,,
== new4w1 round 2
apply     1      distcache      replica-apply SET        1081778.91   runs 1081778.91
apply     1      redis          replica-apply SET        1510139.19   runs 1510139.19
apply,1,distcache,replica-apply SET,1081778.91,,
apply,1,redis,replica-apply SET,1510139.19,,
== new4w4 round 2
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1619803.97   runs 1619803.97
apply     1      redis          replica-apply SET        1497721.14   runs 1497721.14
apply,1,distcache,replica-apply SET,1619803.97,,
apply,1,redis,replica-apply SET,1497721.14,,
== old1 round 3
apply     1      distcache      replica-apply SET         515863.97   runs 515863.97
apply     1      redis          replica-apply SET        1517309.06   runs 1517309.06
apply,1,distcache,replica-apply SET,515863.97,,
apply,1,redis,replica-apply SET,1517309.06,,
== new1 round 3
apply     1      distcache      replica-apply SET         873025.46   runs 873025.46
apply     1      redis          replica-apply SET        1444470.51   runs 1444470.51
apply,1,distcache,replica-apply SET,873025.46,,
apply,1,redis,replica-apply SET,1444470.51,,
== old4 round 3
apply     1      distcache      replica-apply SET         578474.06   runs 578474.06
apply     1      redis          replica-apply SET        1521921.53   runs 1521921.53
apply,1,distcache,replica-apply SET,578474.06,,
apply,1,redis,replica-apply SET,1521921.53,,
== new4w1 round 3
apply     1      distcache      replica-apply SET        1048364.38   runs 1048364.38
apply     1      redis          replica-apply SET        1468814.76   runs 1468814.76
apply,1,distcache,replica-apply SET,1048364.38,,
apply,1,redis,replica-apply SET,1468814.76,,
== new4w4 round 3
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1620192.95   runs 1620192.95
apply     1      redis          replica-apply SET        1509354.91   runs 1509354.91
apply,1,distcache,replica-apply SET,1620192.95,,
apply,1,redis,replica-apply SET,1509354.91,,
DONE
```

## Replica apply probe rerun: new (ae28e21, "ae") against fixed (2ba3dcf, "fix")

Same method. ae1 and fix1: `APPLY_CPU=0`, 1 worker. ae4w4 and fix4w4: `APPLY_CPU=0,1,4,5`, 4 workers.

```
== ae1 round 1
apply     1      distcache      replica-apply SET         888984.66   runs 888984.66
apply     1      redis          replica-apply SET        1465426.78   runs 1465426.78
apply,1,distcache,replica-apply SET,888984.66,,
apply,1,redis,replica-apply SET,1465426.78,,
== fix1 round 1
apply     1      distcache      replica-apply SET         873673.24   runs 873673.24
apply     1      redis          replica-apply SET        1469325.60   runs 1469325.60
apply,1,distcache,replica-apply SET,873673.24,,
apply,1,redis,replica-apply SET,1469325.60,,
== ae4w4 round 1
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1631088.72   runs 1631088.72
apply     1      redis          replica-apply SET        1496101.89   runs 1496101.89
apply,1,distcache,replica-apply SET,1631088.72,,
apply,1,redis,replica-apply SET,1496101.89,,
== fix4w4 round 1
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1642507.01   runs 1642507.01
apply     1      redis          replica-apply SET        1496273.01   runs 1496273.01
apply,1,distcache,replica-apply SET,1642507.01,,
apply,1,redis,replica-apply SET,1496273.01,,
== ae1 round 2
apply     1      distcache      replica-apply SET         875803.01   runs 875803.01
apply     1      redis          replica-apply SET        1507987.32   runs 1507987.32
apply,1,distcache,replica-apply SET,875803.01,,
apply,1,redis,replica-apply SET,1507987.32,,
== fix1 round 2
apply     1      distcache      replica-apply SET         883324.78   runs 883324.78
apply     1      redis          replica-apply SET        1475951.57   runs 1475951.57
apply,1,distcache,replica-apply SET,883324.78,,
apply,1,redis,replica-apply SET,1475951.57,,
== ae4w4 round 2
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1629787.85   runs 1629787.85
apply     1      redis          replica-apply SET        1473975.44   runs 1473975.44
apply,1,distcache,replica-apply SET,1629787.85,,
apply,1,redis,replica-apply SET,1473975.44,,
== fix4w4 round 2
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1623319.30   runs 1623319.30
apply     1      redis          replica-apply SET        1494734.52   runs 1494734.52
apply,1,distcache,replica-apply SET,1623319.30,,
apply,1,redis,replica-apply SET,1494734.52,,
== ae1 round 3
apply     1      distcache      replica-apply SET         889187.58   runs 889187.58
apply     1      redis          replica-apply SET        1502179.93   runs 1502179.93
apply,1,distcache,replica-apply SET,889187.58,,
apply,1,redis,replica-apply SET,1502179.93,,
== fix1 round 3
apply     1      distcache      replica-apply SET         872518.78   runs 872518.78
apply     1      redis          replica-apply SET        1502468.59   runs 1502468.59
apply,1,distcache,replica-apply SET,872518.78,,
apply,1,redis,replica-apply SET,1502468.59,,
== ae4w4 round 3
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1614640.18   runs 1614640.18
apply     1      redis          replica-apply SET        1493156.60   runs 1493156.60
apply,1,distcache,replica-apply SET,1614640.18,,
apply,1,redis,replica-apply SET,1493156.60,,
== fix4w4 round 3
apply args: --replica-apply-workers 4
apply     1      distcache      replica-apply SET        1628841.59   runs 1628841.59
apply     1      redis          replica-apply SET        1479182.09   runs 1479182.09
apply,1,distcache,replica-apply SET,1628841.59,,
apply,1,redis,replica-apply SET,1479182.09,,
DONE
```

## One replica paused (T7): new (ae28e21)

Master and 4 replicas, default `client-output-buffer-limit replica 256mb 64mb 60`; 200,000 1 KiB
`SET`s to warm up, then replica 7105 gets `SIGSTOP` and the master takes 1,500,000 1 KiB `SET`s
(50 clients, pipeline 16). The master container's `memory.current` is sampled every 0.5 s. The
control run is the same without `SIGSTOP`. One round.

```
== T7 distcache
baseline master memory.current 198733824
"SET","215177.16","3.704","0.056","1.919","13.103","21.279","63.135"
burst seconds 7
after: connected_slaves=3 disconnections=1 seconds_since_stop=7
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 641376256 growth 442642432 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
== T7 control (no SIGSTOP)
baseline master memory.current 210763776
"SET","176387.59","4.521","0.056","2.375","15.695","25.263","88.511"
burst seconds 8
after: connected_slaves=4 disconnections=0 seconds_since_stop=9
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 342700032 growth 131936256 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
```

## One replica paused (T7): fixed (2ba3dcf), two rounds

Same method. Round 1:

```
== T7 distcache
baseline master memory.current 222060544
"SET","214469.55","3.713","0.048","1.943","12.951","21.119","57.567"
burst seconds 7
after: connected_slaves=3 disconnections=1 seconds_since_stop=8
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 564793344 growth 342732800 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
== T7 control (no SIGSTOP)
baseline master memory.current 223215616
"SET","175685.17","4.535","0.056","2.367","15.951","25.791","83.519"
burst seconds 9
after: connected_slaves=4 disconnections=0 seconds_since_stop=9
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 334569472 growth 111353856 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
```

Round 2:

```
== T7 distcache
baseline master memory.current 219291648
"SET","217391.30","3.662","0.048","1.847","12.999","21.359","59.807"
burst seconds 7
after: connected_slaves=3 disconnections=1 seconds_since_stop=7
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 579616768 growth 360325120 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
== T7 control (no SIGSTOP)
baseline master memory.current 198656000
"SET","173270.19","4.599","0.056","2.455","16.047","26.127","64.863"
burst seconds 9
after: connected_slaves=4 disconnections=0 seconds_since_stop=9
replica 7102 offset 1817300051 master 1817300051 link up
replica 7103 offset 1817300051 master 1817300051 link up
replica 7104 offset 1817300051 master 1817300051 link up
peak master memory.current 319299584 growth 120643584 bytes (hard limit 268435456)
after SIGCONT: replica 7105 link up connected_slaves=4
```

## Memory spot check: old (1bcde0a) against fixed (2ba3dcf)

One server, no replicas: 2,000,000 `SET`s over 1,000,000 keys with 16 B, 64 B and 1 KiB values
(50 clients, pipeline 16), then `used_memory`, `used_memory_rss` and the container's
`memory.current` (bytes). One run each.

```
rss,old,16,keys=864950,used_memory=89954800,used_memory_rss=286927176,cgroup=280223744
rss,old,64,keys=864349,used_memory=131381048,used_memory_rss=394899816,cgroup=388423680
rss,old,1024,keys=864619,used_memory=961456328,used_memory_rss=2104220792,cgroup=2097565696
rss,new,16,keys=865232,used_memory=89984128,used_memory_rss=312256840,cgroup=305573888
rss,new,64,keys=864375,used_memory=131385000,used_memory_rss=377354584,cgroup=367603712
rss,new,1024,keys=864697,used_memory=961543064,used_memory_rss=1724803992,cgroup=1719279616
```

## WAIT latency: new (ae28e21)

`SET` then `WAIT 1 0` on one connection, 20,000 pairs (scratch tool `waitlat`). Columns: kind,
replicas, round, pairs, p50 µs, p99 µs, max µs, replies short of 1.

```
== WAIT latency (SET + WAIT 1 0, P1, 20000 pairs): kind,replicas,n,p50_us,p99_us,max_us,short_acks
wait,distcache,2,1,20000,387,1483,4924,0
wait,distcache,4,1,20000,275,1391,4916,0
wait,redis,2,1,20000,111,158,1609,0
wait,redis,4,1,20000,133,175,4005,0
wait,distcache,2,2,20000,389,1484,4279,0
wait,distcache,4,2,20000,270,1389,4482,0
wait,redis,2,2,20000,111,145,452,0
wait,redis,4,2,20000,136,185,3462,0
wait,distcache,2,3,20000,393,1490,6845,0
wait,distcache,4,3,20000,273,1394,4847,0
wait,redis,2,3,20000,110,146,487,0
wait,redis,4,3,20000,136,175,2671,0
```

## Durability and replication e2e: new (ae28e21)

`cd src/test/e2e && go test -run "Crash|Replica" -count=3 -v ./...` in `golang:1.27` on the host
(`--cpus=4`). `TestPartialResyncAfterReplicaRestart` skips itself when it hits known bug B27
(a restarted replica does a full resync instead of continuing).

```
--- PASS: TestCrashKeepsEveryAcknowledgedWrite (7.14s)
--- PASS: TestCrashKeepsEveryAcknowledgedWriteWithReplicas (0.84s)
--- PASS: TestReplicationPropagates (0.14s)
--- SKIP: TestPartialResyncAfterReplicaRestart (0.07s)
--- PASS: TestChainedReplica (0.05s)
--- PASS: TestReplicaPFCountStaysLocal (0.06s)
--- PASS: TestFourReplicasSurviveKillUnderPipelinedLoad (4.04s)
--- PASS: TestStoppedReplicaDroppedAtLimitThenResyncs (1.90s)
--- PASS: TestCrashRecoveryEverysec (6.68s)
--- PASS: TestWebEdit_ReplicaRefuses (0.23s)
--- PASS: TestWebServer_ReplicationBothSides (0.24s)
--- PASS: TestCrashKeepsEveryAcknowledgedWrite (5.15s)
--- PASS: TestCrashKeepsEveryAcknowledgedWriteWithReplicas (0.85s)
--- PASS: TestReplicationPropagates (0.12s)
--- SKIP: TestPartialResyncAfterReplicaRestart (0.06s)
--- PASS: TestChainedReplica (0.05s)
--- PASS: TestReplicaPFCountStaysLocal (0.06s)
--- PASS: TestFourReplicasSurviveKillUnderPipelinedLoad (4.03s)
--- PASS: TestStoppedReplicaDroppedAtLimitThenResyncs (2.04s)
--- PASS: TestCrashRecoveryEverysec (6.74s)
--- PASS: TestWebEdit_ReplicaRefuses (0.23s)
--- PASS: TestWebServer_ReplicationBothSides (0.24s)
--- PASS: TestCrashKeepsEveryAcknowledgedWrite (5.04s)
--- PASS: TestCrashKeepsEveryAcknowledgedWriteWithReplicas (0.83s)
--- PASS: TestReplicationPropagates (0.18s)
--- SKIP: TestPartialResyncAfterReplicaRestart (0.06s)
--- PASS: TestChainedReplica (0.05s)
--- PASS: TestReplicaPFCountStaysLocal (0.05s)
--- PASS: TestFourReplicasSurviveKillUnderPipelinedLoad (4.09s)
--- PASS: TestStoppedReplicaDroppedAtLimitThenResyncs (2.10s)
--- PASS: TestCrashRecoveryEverysec (6.67s)
--- PASS: TestWebEdit_ReplicaRefuses (0.23s)
--- PASS: TestWebServer_ReplicationBothSides (0.25s)
PASS
ok  	github.com/rabbicse/distcache/src/test/e2e	60.541s
rc=0
```

## Load average on the host

Before each block of runs (`uptime` on the host; times are the host's, UTC):

```
real-shared-old  14:33:48 up 5 days, 57 min,  1 user,  load average: 0.85, 0.76, 0.73
real-shared-new-w1  14:38:09 up 5 days,  1:01,  1 user,  load average: 8.88, 5.27, 2.61
real-shared-new-w4  14:42:15 up 5 days,  1:05,  2 users,  load average: 8.67, 6.97, 3.92
real-split-old  14:46:32 up 5 days,  1:09,  1 user,  load average: 8.06, 7.92, 5.08
real-split-new-w1  14:51:51 up 5 days,  1:15,  1 user,  load average: 5.20, 6.02, 5.05
real-split-new-w4  14:56:46 up 5 days,  1:20,  1 user,  load average: 5.70, 5.57, 5.09
null-old  15:01:40 up 5 days,  1:25,  1 user,  load average: 6.77, 5.91, 5.31
null-new  15:03:40 up 5 days,  1:27,  1 user,  load average: 5.27, 5.61, 5.27
wait  15:05:36 up 5 days,  1:28,  1 user,  load average: 5.10, 5.47, 5.26
t7  15:07:52 up 5 days,  1:31,  1 user,  load average: 3.01, 4.40, 4.88
t4  15:08:27 up 5 days,  1:31,  1 user,  load average: 6.55, 5.14, 5.11
t4aof  15:17:41 up 5 days,  1:41,  1 user,  load average: 4.98, 5.17, 5.12
micro  15:28:15 up 5 days,  1:51,  2 users,  load average: 3.19, 4.83, 5.02
crash  15:33:57 up 5 days,  1:57,  1 user,  load average: 4.05, 3.82, 4.46
```

During the first apply probe (T5, old against new):

```
 14:30:55 up 5 days, 54 min,  1 user,  load average: 0.39, 0.64, 0.69
 14:31:07 up 5 days, 54 min,  1 user,  load average: 0.48, 0.65, 0.69
 14:31:20 up 5 days, 54 min,  1 user,  load average: 0.53, 0.65, 0.69
 14:31:32 up 5 days, 54 min,  1 user,  load average: 0.60, 0.67, 0.70
 14:31:42 up 5 days, 55 min,  1 user,  load average: 0.82, 0.71, 0.71
 14:31:51 up 5 days, 55 min,  1 user,  load average: 0.78, 0.70, 0.71
 14:32:03 up 5 days, 55 min,  1 user,  load average: 0.81, 0.71, 0.71
 14:32:13 up 5 days, 55 min,  1 user,  load average: 0.77, 0.71, 0.71
 14:32:24 up 5 days, 55 min,  1 user,  load average: 0.75, 0.71, 0.71
 14:32:34 up 5 days, 55 min,  1 user,  load average: 0.87, 0.73, 0.72
 14:32:43 up 5 days, 56 min,  1 user,  load average: 0.96, 0.75, 0.73
 14:32:56 up 5 days, 56 min,  1 user,  load average: 0.90, 0.75, 0.73
 14:33:06 up 5 days, 56 min,  1 user,  load average: 0.92, 0.76, 0.73
 14:33:17 up 5 days, 56 min,  1 user,  load average: 0.86, 0.75, 0.73
 14:33:26 up 5 days, 56 min,  1 user,  load average: 0.80, 0.74, 0.73
```

During the apply probe rerun (ae28e21 against 2ba3dcf):

```
 15:35:30 up 5 days,  1:58,  1 user,  load average: 5.67, 4.54, 4.67
 15:35:42 up 5 days,  1:59,  1 user,  load average: 5.12, 4.46, 4.64
 15:36:00 up 5 days,  1:59,  1 user,  load average: 4.01, 4.25, 4.56
 15:36:11 up 5 days,  1:59,  1 user,  load average: 3.99, 4.24, 4.56
 15:36:21 up 5 days,  1:59,  1 user,  load average: 3.46, 4.12, 4.51
 15:36:33 up 5 days,  1:59,  1 user,  load average: 3.08, 4.02, 4.48
 15:36:46 up 5 days,  2:00,  1 user,  load average: 2.55, 3.85, 4.41
 15:36:56 up 5 days,  2:00,  1 user,  load average: 2.31, 3.76, 4.38
 15:37:07 up 5 days,  2:00,  1 user,  load average: 2.11, 3.66, 4.34
 15:37:18 up 5 days,  2:00,  1 user,  load average: 1.86, 3.56, 4.30
 15:37:33 up 5 days,  2:00,  1 user,  load average: 1.61, 3.42, 4.24
 15:37:45 up 5 days,  2:01,  1 user,  load average: 1.48, 3.30, 4.19
```

Before the `everysec` rerun:

```
 15:47:03 up 5 days,  2:10,  2 users,  load average: 5.50, 5.00, 4.44
29.10.1
```
