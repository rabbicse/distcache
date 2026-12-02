# Hash, set and sorted-set writes on a Linux server, 2026-12-02 to 2026-12-03

Intel Core i7-4790 (4 cores, 8 threads), Ubuntu, kernel 6.8; Redis 8.4.8 in Docker.
Server on CPUs 0,1,4,5 and load tool on 2,3,6,7. Other services on the machine
used about 1.7 cores, so treat differences under about 5% as noise.
Thousands of ops/s: median, ratio to the first column, then the three runs.
`docs/benchmarks.md` ("Hash, set and sorted-set writes") explains them.

## Final: master against the branch

`old` is master at 2f2ad21, `new` the branch at dd8201b.

```
BENCH_SSH=... BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 SERVER_CPUS=0,1,4,5 \
  CLIENT_CPUS=2,3,6,7 REPS=3 scripts/bench-compare.sh old=master new=WORKTREE redis
```

```
cell               test  | old                        | new                        | redis                     
P1 c50             get   |   251 1.00x (227/251/252)  |   252 1.00x (222/252/269)  |   193 0.77x (189/193/200) 
P1 c50             set   |   228 1.00x (225/228/239)  |   244 1.07x (224/244/253)  |   179 0.78x (178/179/186) 
P16 c50            get   |  1225 1.00x (1191/1225/1247) |  1519 1.24x (1511/1519/1608) |  1125 0.92x (1035/1125/1139)
P16 c50            set   |   966 1.00x (961/966/1009) |  1201 1.24x (1193/1201/1206) |   939 0.97x (901/939/977) 
P16 c500           get   |  1173 1.00x (1068/1173/1175) |  1546 1.32x (1432/1546/1556) |  1058 0.90x (911/1058/1073)
P16 c500           set   |   979 1.00x (946/979/981)  |  1208 1.23x (1187/1208/1236) |   852 0.87x (785/852/898) 
P16 c50 spread     hset  |   818 1.00x (716/818/827)  |   971 1.19x (911/971/1013) |   839 1.03x (823/839/842) 
P16 c50 spread     sadd  |   803 1.00x (799/803/816)  |   944 1.17x (760/944/948)  |   766 0.95x (701/766/773) 
P16 c50 spread     zadd  |   506 1.00x (340/506/508)  |   758 1.50x (666/758/770)  |   570 1.13x (562/570/592) 
P16 c50 one key    sadd  |   674 1.00x (667/674/739)  |   852 1.26x (813/852/854)  |   855 1.27x (783/855/893) 
P16 c50 one key    zadd  |   156 1.00x (151/156/158)  |   334 2.13x (329/334/339)  |   264 1.69x (256/264/283) 
P1 c50 one key     zadd  |   155 1.00x (149/155/158)  |   201 1.29x (198/201/210)  |   134 0.87x (132/134/140) 
```

## Run 1: the sorted-set B+tree alone

`btree` is commit 9eb183e (the same command with `btree=9eb183e` in place of `new`).

```
cell               test  | old                        | btree                      | redis                     
P1 c50             get   |   253 1.00x (248/253/261)  |   253 1.00x (248/253/258)  |   202 0.80x (195/202/203) 
P1 c50             set   |   242 1.00x (237/242/243)  |   238 0.98x (225/238/243)  |   193 0.80x (189/193/195) 
P16 c50            get   |  1247 1.00x (1215/1247/1277) |  1254 1.01x (1243/1254/1258) |  1153 0.92x (1139/1153/1156)
P16 c50            set   |  1021 1.00x (1014/1021/1028) |   997 0.98x (996/997/1007) |   970 0.95x (915/970/979) 
P16 c500           get   |  1184 1.00x (1178/1184/1197) |  1178 1.00x (1172/1178/1183) |  1044 0.88x (1000/1044/1061)
P16 c500           set   |   985 1.00x (981/985/991)  |   963 0.98x (950/963/983)  |   908 0.92x (889/908/912) 
P16 c50 spread     hset  |   838 1.00x (825/838/856)  |   832 0.99x (829/832/835)  |   863 1.03x (846/863/867) 
P16 c50 spread     sadd  |   845 1.00x (841/845/847)  |   837 0.99x (820/837/840)  |   771 0.91x (766/771/777) 
P16 c50 spread     zadd  |   493 1.00x (484/493/522)  |   590 1.20x (589/590/604)  |   595 1.21x (588/595/595) 
P16 c50 one key    sadd  |   740 1.00x (731/740/758)  |   752 1.02x (743/752/758)  |   864 1.17x (853/864/871) 
P16 c50 one key    zadd  |   163 1.00x (161/163/164)  |   263 1.62x (259/263/264)  |   284 1.74x (281/284/289) 
P1 c50 one key     zadd  |   160 1.00x (152/160/165)  |   190 1.18x (182/190/190)  |   135 0.84x (135/135/138) 
```

## Run 2: each change on top of the previous one

`btree` 9eb183e; `args` adds the allocation-free SADD/ZADD argument handling;
`pad` adds cache-line padding of `Shard` and the command statistics (dropped);
`ctx` adds the reused command context; `hash` adds the slice-based hash
(64-field threshold). The `ctx` and `hash` columns also include the padding;
on the branch they were re-applied without it.

```
cell               test  | btree                      | args                       | pad                        | ctx                        | hash                       | redis                     
P1 c50             get   |   250 1.00x (243/250/259)  |   258 1.03x (257/258/262)  |   252 1.01x (249/252/261)  |   270 1.08x (259/270/270)  |   266 1.06x (265/266/272)  |   194 0.78x (188/194/195) 
P1 c50             set   |   240 1.00x (221/240/240)  |   231 0.97x (225/231/242)  |   238 0.99x (237/238/238)  |   240 1.00x (239/240/257)  |   254 1.06x (244/254/255)  |   182 0.76x (179/182/183) 
P16 c50            get   |  1245 1.00x (1144/1245/1256) |  1239 1.00x (1214/1239/1254) |  1241 1.00x (1205/1241/1249) |  1578 1.27x (1537/1578/1591) |  1569 1.26x (1550/1569/1586) |  1071 0.86x (1036/1071/1115)
P16 c50            set   |   977 1.00x (975/977/1004) |  1004 1.03x (1003/1004/1007) |  1002 1.03x (986/1002/1015) |  1196 1.22x (1193/1196/1229) |  1215 1.24x (1215/1215/1223) |   926 0.95x (901/926/930) 
P16 c500           get   |  1164 1.00x (1112/1164/1174) |  1178 1.01x (1176/1178/1192) |  1172 1.01x (1160/1172/1189) |  1500 1.29x (1472/1500/1558) |  1519 1.30x (1507/1519/1551) |   954 0.82x (916/954/1062)
P16 c500           set   |   976 1.00x (944/976/977)  |   952 0.98x (901/952/978)  |   986 1.01x (976/986/989)  |  1232 1.26x (1215/1232/1240) |  1236 1.27x (1188/1236/1253) |   828 0.85x (750/828/891) 
P16 c50 spread     hset  |   849 1.00x (624/849/849)  |   811 0.96x (779/811/831)  |   840 0.99x (827/840/851)  |   981 1.16x (940/981/994)  |  1005 1.18x (998/1005/1029) |   822 0.97x (775/822/873) 
P16 c50 spread     sadd  |   829 1.00x (765/829/830)  |   823 0.99x (817/823/835)  |   812 0.98x (809/812/826)  |   960 1.16x (956/960/963)  |   966 1.16x (947/966/982)  |   726 0.88x (674/726/763) 
P16 c50 spread     zadd  |   612 1.00x (445/612/620)  |   631 1.03x (609/631/637)  |   645 1.05x (636/645/675)  |   737 1.20x (735/737/757)  |   739 1.21x (707/739/791)  |   546 0.89x (522/546/585) 
P16 c50 one key    sadd  |   730 1.00x (718/730/780)  |   756 1.04x (725/756/758)  |   732 1.00x (730/732/746)  |   838 1.15x (838/838/842)  |   835 1.14x (818/835/860)  |   809 1.11x (777/809/846) 
P16 c50 one key    zadd  |   260 1.00x (256/260/267)  |   301 1.16x (292/301/301)  |   298 1.14x (295/298/302)  |   326 1.25x (315/326/329)  |   333 1.28x (320/333/337)  |   256 0.98x (243/256/265) 
P1 c50 one key     zadd  |   180 1.00x (176/180/190)  |   198 1.10x (196/198/202)  |   191 1.06x (190/191/200)  |   199 1.10x (194/199/209)  |   198 1.10x (190/198/207)  |   127 0.71x (122/127/129) 
```

## Run 3: lock yields (dropped)

A reduced script running only the collection cells. `y16` is the branch at
dbf191e (`lockYields = 16`); `y4` and `y48` change only that constant.

```
cell               test  | y16                        | y4                         | y48                        | redis                     
P16 c50 spread     sadd  |   947 1.00x (907/947/956)  |   935 0.99x (921/935/946)  |   951 1.00x (944/951/955)  |   772 0.82x (756/772/776) 
P16 c50 spread     zadd  |   800 1.00x (788/800/801)  |   792 0.99x (769/792/799)  |   795 0.99x (791/795/814)  |   589 0.74x (575/589/597) 
P16 c50 one key    sadd  |   856 1.00x (854/856/862)  |   849 0.99x (846/849/853)  |   861 1.01x (860/861/865)  |   880 1.03x (841/880/882) 
P16 c50 one key    zadd  |   338 1.00x (333/338/344)  |   306 0.91x (305/306/308)  |   339 1.00x (339/339/340)  |   285 0.84x (280/285/286) 
```

## Run 4: server memory after each load

One fresh server per variant and load (50 clients, 16 per batch,
`-n 2000000 -r 100000`), then `VmRSS` and `INFO memory` `used_memory`.
DistCache's `used_memory` is its own per-entry estimate, not the Go heap.
`old` is master, `new` the branch at dd8201b.

```
variant  workload           rss_mb used_memory_mb
old      hset spread         164.5           14.9
new      hset spread          75.7           14.9
redis    hset spread          22.3            9.0
old      zadd spread         831.4          202.7
new      zadd spread         283.8          202.7
redis    zadd spread          84.7           49.7
old      sadd spread         363.0          111.1
new      sadd spread         296.6          111.1
redis    sadd spread          71.7           40.2
old      zadd one key        237.3           84.0
new      zadd one key        154.0           84.0
redis    zadd one key         97.9           79.5
old      sadd one key        127.8           44.4
new      sadd one key        100.5           44.4
redis    sadd one key         47.1           26.1
```
