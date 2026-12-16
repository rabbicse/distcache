# GloVe-100 vector search: Redis 8.12.2 and DistCache 2.1.0 (2026-12-16)

`vectorbench` with `glove-100-angular` (1,183,514 x 100, 1,000 queries, shipped
ground truth) against each server alone in Docker on the i7-4790 host: `VADD ... Q8
M 16 EF 200 CAS` by 8 loaders at pipeline 16, then `VSIM ... COUNT 10 EF 200` by
50 clients, 100,000 searches. One run per server, in the order below. Output
unedited.

```
== host
CPU(s):                                  8
Model name:                              Intel(R) Core(TM) i7-4790 CPU @ 3.60GHz
Thread(s) per core:                      2
CPU(s) scaling MHz:                      94%
 12:14:03 up 23:14,  1 user,  load average: 5.53, 4.99, 4.48
Wed Dec 16 12:14:03 UTC 2026
== redis-default 12:14:03
redis_version:8.12.2
server    Redis 8.12.2 at 127.0.0.1:7411
dataset   glove-100-angular/redis-default: 1183514 of 1183514 vectors x 100 dims, 1000 queries, keys=1
vadd      Q8 M=16 EF=200 CAS, loaders=8 pipeline=16
vsim      COUNT 10 EF=200
truth     file glove-100-angular.gt.ivecs (0.0s)
ingest    1183514 vectors in 659.03s (1796 vectors/s)
memory    used_memory 982.8 MB after load, 869 bytes per vector
recall    0.8570 at 10 over 1000 queries
searches  100000 operations per client count
clients    searches   wall_s   searches/s    p50_ms    p99_ms
50           100000    42.64         2345    20.323    44.179
EXIT 0 (redis-default)
used_memory:1030545064
used_memory_human:982.80M
container mem 1.006GiB / 22.89GiB
== redis-io4 12:25:49
redis_version:8.12.2
server    Redis 8.12.2 at 127.0.0.1:7411
dataset   glove-100-angular/redis-io4: 1183514 of 1183514 vectors x 100 dims, 1000 queries, keys=1
vadd      Q8 M=16 EF=200 CAS, loaders=8 pipeline=16
vsim      COUNT 10 EF=200
truth     file glove-100-angular.gt.ivecs (0.0s)
ingest    1183514 vectors in 698.63s (1694 vectors/s)
memory    used_memory 983.4 MB after load, 870 bytes per vector
recall    0.8543 at 10 over 1000 queries
searches  100000 operations per client count
clients    searches   wall_s   searches/s    p50_ms    p99_ms
50           100000    58.87         1699    28.368    56.112
EXIT 0 (redis-io4)
used_memory:1031138648
used_memory_human:983.37M
container mem 1022MiB / 22.89GiB
== distcache 12:38:30
redis_version:8.4.0
distcache_version:2.1.0
server    DistCache 2.1.0 (redis_version 8.4.0) at 127.0.0.1:7411
dataset   glove-100-angular/distcache: 1183514 of 1183514 vectors x 100 dims, 1000 queries, keys=1
vadd      Q8 M=16 EF=200 CAS, loaders=8 pipeline=16
vsim      COUNT 10 EF=200
truth     file glove-100-angular.gt.ivecs (0.0s)
ingest    1183514 vectors in 656.21s (1804 vectors/s)
memory    used_memory 640.5 MB after load, 568 bytes per vector
recall    0.8569 at 10 over 1000 queries
searches  100000 operations per client count
clients    searches   wall_s   searches/s    p50_ms    p99_ms
50           100000    37.55         2663    16.861    37.627
EXIT 0 (distcache)
used_memory:671662844
used_memory_human:640.55M
container mem 1.455GiB / 22.89GiB
```
