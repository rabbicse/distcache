# Race against Redis 8.12.2 (2026-12-16)

`scripts/race/all.sh` at f8b807a, 3 rounds, on the Linux server (Intel Core
i7-4790, 4 cores, 8 threads, Docker, `--network host`). Redis 8.12.2 from the
`redis` image; DistCache 2.1.0 built from the same commit. Servers on CPUs
0,1,4,5, `redis-benchmark` on 2,3,6,7:

```sh
redis-benchmark -t set,get -n 10000000 -c 50 -P 16 -r 100000 --threads 4 [--cluster]
```

Server command lines:

```text
single       redis-server --bind 127.0.0.1 --save '' --appendonly no --dir /data
             distcache-server --web-port 0 --bind 127.0.0.1 --save '' --appendonly no --dir /data
iothreads    redis-server ... --io-threads 4
             distcache-server ... (defaults)
replication  redis-server ... (primary and replica)
             distcache-server ... --threads 2 (primary and replica)
cluster      redis-server ... --cluster-enabled yes --cluster-bus-port-protected-mode no
             distcache-server ... --cluster-enabled yes --threads 2
```

## Medians

```text
scenario                    redis s   distcache s     ratio   runs redis | distcache
single                        23.06         14.80     1.56x   22.811/23.062/23.062 | 14.801/14.802/14.805
iothreads                     14.55         14.55     1.00x   14.553/14.552/14.556 | 14.304/14.555/14.555
replication                   27.08         26.07     1.04x   27.082/27.085/26.578 | 26.066/26.063/26.562
  of which catch-up            0.01          0.01     0.89x   0.009/0.008/0.008 | 0.010/0.009/0.008
cluster                       13.31         17.80     0.75x   13.556/13.307/13.304 | 17.804/17.805/18.308
```

The ratio is Redis's time divided by DistCache's: above 1 DistCache finished first.

## Every run

```csv
date,run,rep,scenario,server,requests,clients,pipeline,tests,metric,value
2026-12-16T12:04:14Z,summary-f8b807a,1,single,redis,10000000,50,16,set+get,wall_s,22.811
2026-12-16T12:04:14Z,summary-f8b807a,1,single,redis,10000000,50,16,set+get,ops_s:SET,815794
2026-12-16T12:04:14Z,summary-f8b807a,1,single,redis,10000000,50,16,set+get,ops_s:GET,952018
2026-12-16T12:04:31Z,summary-f8b807a,1,single,distcache,10000000,50,16,set+get,wall_s,14.801
2026-12-16T12:04:31Z,summary-f8b807a,1,single,distcache,10000000,50,16,set+get,ops_s:SET,1250000
2026-12-16T12:04:31Z,summary-f8b807a,1,single,distcache,10000000,50,16,set+get,ops_s:GET,1481262
2026-12-16T12:04:51Z,summary-f8b807a,1,iothreads,redis,10000000,50,16,set+get,wall_s,14.553
2026-12-16T12:04:51Z,summary-f8b807a,1,iothreads,redis,10000000,50,16,set+get,ops_s:SET,1176194
2026-12-16T12:04:51Z,summary-f8b807a,1,iothreads,redis,10000000,50,16,set+get,ops_s:GET,1666667
2026-12-16T12:05:08Z,summary-f8b807a,1,iothreads,distcache,10000000,50,16,set+get,wall_s,14.304
2026-12-16T12:05:08Z,summary-f8b807a,1,iothreads,distcache,10000000,50,16,set+get,ops_s:SET,1289657
2026-12-16T12:05:08Z,summary-f8b807a,1,iothreads,distcache,10000000,50,16,set+get,ops_s:GET,1538225
2026-12-16T12:05:46Z,summary-f8b807a,1,replication,redis,10000000,50,16,set+get,wall_s,27.082
2026-12-16T12:05:46Z,summary-f8b807a,1,replication,redis,10000000,50,16,set+get,burst_s,27.073
2026-12-16T12:05:46Z,summary-f8b807a,1,replication,redis,10000000,50,16,set+get,catchup_s,0.009
2026-12-16T12:05:46Z,summary-f8b807a,1,replication,redis,10000000,50,16,set+get,ops_s:SET,605364
2026-12-16T12:05:46Z,summary-f8b807a,1,replication,redis,10000000,50,16,set+get,ops_s:GET,951928
2026-12-16T12:06:17Z,summary-f8b807a,1,replication,distcache,10000000,50,16,set+get,wall_s,26.066
2026-12-16T12:06:17Z,summary-f8b807a,1,replication,distcache,10000000,50,16,set+get,burst_s,26.056
2026-12-16T12:06:17Z,summary-f8b807a,1,replication,distcache,10000000,50,16,set+get,catchup_s,0.010
2026-12-16T12:06:17Z,summary-f8b807a,1,replication,distcache,10000000,50,16,set+get,ops_s:SET,588097
2026-12-16T12:06:17Z,summary-f8b807a,1,replication,distcache,10000000,50,16,set+get,ops_s:GET,1110988
2026-12-16T12:06:39Z,summary-f8b807a,1,cluster,redis,10000000,50,16,set+get,wall_s,13.556
2026-12-16T12:06:39Z,summary-f8b807a,1,cluster,redis,10000000,50,16,set+get,ops_s:SET,1289491
2026-12-16T12:06:39Z,summary-f8b807a,1,cluster,redis,10000000,50,16,set+get,ops_s:GET,1738526
2026-12-16T12:07:02Z,summary-f8b807a,1,cluster,distcache,10000000,50,16,set+get,wall_s,17.804
2026-12-16T12:07:02Z,summary-f8b807a,1,cluster,distcache,10000000,50,16,set+get,ops_s:SET,909008
2026-12-16T12:07:02Z,summary-f8b807a,1,cluster,distcache,10000000,50,16,set+get,ops_s:GET,1481262
2026-12-16T12:07:31Z,summary-f8b807a,2,single,redis,10000000,50,16,set+get,wall_s,23.062
2026-12-16T12:07:31Z,summary-f8b807a,2,single,redis,10000000,50,16,set+get,ops_s:SET,799424
2026-12-16T12:07:31Z,summary-f8b807a,2,single,redis,10000000,50,16,set+get,ops_s:GET,952018
2026-12-16T12:07:48Z,summary-f8b807a,2,single,distcache,10000000,50,16,set+get,wall_s,14.802
2026-12-16T12:07:48Z,summary-f8b807a,2,single,distcache,10000000,50,16,set+get,ops_s:SET,1249844
2026-12-16T12:07:48Z,summary-f8b807a,2,single,distcache,10000000,50,16,set+get,ops_s:GET,1481043
2026-12-16T12:08:08Z,summary-f8b807a,2,iothreads,redis,10000000,50,16,set+get,wall_s,14.552
2026-12-16T12:08:08Z,summary-f8b807a,2,iothreads,redis,10000000,50,16,set+get,ops_s:SET,1211828
2026-12-16T12:08:08Z,summary-f8b807a,2,iothreads,redis,10000000,50,16,set+get,ops_s:GET,1599744
2026-12-16T12:08:25Z,summary-f8b807a,2,iothreads,distcache,10000000,50,16,set+get,wall_s,14.555
2026-12-16T12:08:25Z,summary-f8b807a,2,iothreads,distcache,10000000,50,16,set+get,ops_s:SET,1249688
2026-12-16T12:08:25Z,summary-f8b807a,2,iothreads,distcache,10000000,50,16,set+get,ops_s:GET,1537988
2026-12-16T12:09:04Z,summary-f8b807a,2,replication,redis,10000000,50,16,set+get,wall_s,27.085
2026-12-16T12:09:04Z,summary-f8b807a,2,replication,redis,10000000,50,16,set+get,burst_s,27.077
2026-12-16T12:09:04Z,summary-f8b807a,2,replication,redis,10000000,50,16,set+get,catchup_s,0.008
2026-12-16T12:09:04Z,summary-f8b807a,2,replication,redis,10000000,50,16,set+get,ops_s:SET,605290
2026-12-16T12:09:04Z,summary-f8b807a,2,replication,redis,10000000,50,16,set+get,ops_s:GET,951656
2026-12-16T12:09:34Z,summary-f8b807a,2,replication,distcache,10000000,50,16,set+get,wall_s,26.063
2026-12-16T12:09:34Z,summary-f8b807a,2,replication,distcache,10000000,50,16,set+get,burst_s,26.054
2026-12-16T12:09:34Z,summary-f8b807a,2,replication,distcache,10000000,50,16,set+get,catchup_s,0.009
2026-12-16T12:09:34Z,summary-f8b807a,2,replication,distcache,10000000,50,16,set+get,ops_s:SET,588097
2026-12-16T12:09:34Z,summary-f8b807a,2,replication,distcache,10000000,50,16,set+get,ops_s:GET,1111111
2026-12-16T12:09:56Z,summary-f8b807a,2,cluster,redis,10000000,50,16,set+get,wall_s,13.307
2026-12-16T12:09:56Z,summary-f8b807a,2,cluster,redis,10000000,50,16,set+get,ops_s:SET,1332268
2026-12-16T12:09:56Z,summary-f8b807a,2,cluster,redis,10000000,50,16,set+get,ops_s:GET,1738828
2026-12-16T12:10:19Z,summary-f8b807a,2,cluster,distcache,10000000,50,16,set+get,wall_s,17.805
2026-12-16T12:10:19Z,summary-f8b807a,2,cluster,distcache,10000000,50,16,set+get,ops_s:SET,908926
2026-12-16T12:10:19Z,summary-f8b807a,2,cluster,distcache,10000000,50,16,set+get,ops_s:GET,1481262
2026-12-16T12:10:48Z,summary-f8b807a,3,single,redis,10000000,50,16,set+get,wall_s,23.062
2026-12-16T12:10:48Z,summary-f8b807a,3,single,redis,10000000,50,16,set+get,ops_s:SET,799424
2026-12-16T12:10:48Z,summary-f8b807a,3,single,redis,10000000,50,16,set+get,ops_s:GET,952018
2026-12-16T12:11:05Z,summary-f8b807a,3,single,distcache,10000000,50,16,set+get,wall_s,14.805
2026-12-16T12:11:05Z,summary-f8b807a,3,single,distcache,10000000,50,16,set+get,ops_s:SET,1249375
2026-12-16T12:11:05Z,summary-f8b807a,3,single,distcache,10000000,50,16,set+get,ops_s:GET,1481262
2026-12-16T12:11:25Z,summary-f8b807a,3,iothreads,redis,10000000,50,16,set+get,wall_s,14.556
2026-12-16T12:11:25Z,summary-f8b807a,3,iothreads,redis,10000000,50,16,set+get,ops_s:SET,1175917
2026-12-16T12:11:25Z,summary-f8b807a,3,iothreads,redis,10000000,50,16,set+get,ops_s:GET,1666389
2026-12-16T12:11:42Z,summary-f8b807a,3,iothreads,distcache,10000000,50,16,set+get,wall_s,14.555
2026-12-16T12:11:42Z,summary-f8b807a,3,iothreads,distcache,10000000,50,16,set+get,ops_s:SET,1289823
2026-12-16T12:11:42Z,summary-f8b807a,3,iothreads,distcache,10000000,50,16,set+get,ops_s:GET,1481043
2026-12-16T12:12:25Z,summary-f8b807a,3,replication,redis,10000000,50,16,set+get,wall_s,26.578
2026-12-16T12:12:25Z,summary-f8b807a,3,replication,redis,10000000,50,16,set+get,burst_s,26.570
2026-12-16T12:12:25Z,summary-f8b807a,3,replication,redis,10000000,50,16,set+get,catchup_s,0.008
2026-12-16T12:12:25Z,summary-f8b807a,3,replication,redis,10000000,50,16,set+get,ops_s:SET,624337
2026-12-16T12:12:25Z,summary-f8b807a,3,replication,redis,10000000,50,16,set+get,ops_s:GET,952109
2026-12-16T12:12:57Z,summary-f8b807a,3,replication,distcache,10000000,50,16,set+get,wall_s,26.562
2026-12-16T12:12:57Z,summary-f8b807a,3,replication,distcache,10000000,50,16,set+get,burst_s,26.554
2026-12-16T12:12:57Z,summary-f8b807a,3,replication,distcache,10000000,50,16,set+get,catchup_s,0.008
2026-12-16T12:12:57Z,summary-f8b807a,3,replication,distcache,10000000,50,16,set+get,ops_s:SET,579576
2026-12-16T12:12:57Z,summary-f8b807a,3,replication,distcache,10000000,50,16,set+get,ops_s:GET,1081081
2026-12-16T12:13:24Z,summary-f8b807a,3,cluster,redis,10000000,50,16,set+get,wall_s,13.304
2026-12-16T12:13:24Z,summary-f8b807a,3,cluster,redis,10000000,50,16,set+get,ops_s:SET,1332978
2026-12-16T12:13:24Z,summary-f8b807a,3,cluster,redis,10000000,50,16,set+get,ops_s:GET,1738526
2026-12-16T12:13:48Z,summary-f8b807a,3,cluster,distcache,10000000,50,16,set+get,wall_s,18.308
2026-12-16T12:13:48Z,summary-f8b807a,3,cluster,distcache,10000000,50,16,set+get,ops_s:SET,929973
2026-12-16T12:13:48Z,summary-f8b807a,3,cluster,distcache,10000000,50,16,set+get,ops_s:GET,1332445
```
