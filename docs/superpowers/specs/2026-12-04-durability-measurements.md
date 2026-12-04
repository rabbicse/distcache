# Durability: measurement log

Raw data for [2026-12-04-durability-design.md](2026-12-04-durability-design.md). Numbers are as measured;
nothing is rounded up.

## Host

192.168.0.50, measured 2026-12-04.

```
$ df -T ~/distcache-ci/dur
Filesystem     Type 1K-blocks     Used Available Use% Mounted on
/dev/sda3      ext4 473534568 24195428 425211396   6% /
$ lsblk -o NAME,TYPE,SIZE,ROTA,MODEL,FSTYPE,MOUNTPOINT
sda    disk 476.9G    0 Bestoss S218 512
|-sda1 part     1G    0                  vfat   /boot/efi
|-sda2 part    16G    0                  swap   [SWAP]
`-sda3 part 459.9G    0                  ext4   /
$ nproc; free -g; uname -r
8
Mem: 23 total
6.8.0-151-generic
```

SATA SSD (non-rotational), consumer model, no power-loss protection that we know of. All server data dirs
were bind-mounted from `~/distcache-ci/dur/data` on that ext4 file system (not tmpfs). Other containers
were running on the host (MongoDB x4, PostgreSQL, MySQL, ClickHouse, two Redis instances); they were not
under load from us, but their background activity is a possible noise source.

Builds: DistCache at 936b4f8 (`distcache-server-base`) and the prototype commit 5b53ce0 (`distcache-server-proto`),
both `CGO_ENABLED=0 go build` in `golang:1.27` (go1.27.4 linux/amd64). Redis: `redis:8.4.8` image.

## Scripts

All scripts lived in `~/distcache-ci/dur/scripts` on the host. Containers are named `distcache-dur-*`
and use `--network host`.

`srv.sh start KIND MODE PORT` wipes the data dir and starts one server:

```
# DistCache (KIND dc or proto)
docker run -d --name distcache-dur-$kind-$port --network host -v ~/distcache-ci/dur:/src -w /src golang:1.27 \
  /src/bin/distcache-server-{base|proto} --port $port --dir /src/data/$kind-$port \
  --appendonly yes --appendfsync $mode --save "" --web-port 0
# Redis
docker run -d --name distcache-dur-redis-$port --network host -v ~/distcache-ci/dur/data/redis-$port:/data \
  redis:8.4.8 redis-server --port $port --appendonly yes --appendfsync $mode --save ""
```

`bench.sh PORT CLIENTS PIPELINE N` (identical for both servers):

```
docker run --rm --network host redis:8.4.8 \
  redis-benchmark -p $PORT -t set -n $N -c $CLIENTS -P $PIPELINE -r 100000 -d 16 --csv
```

`matrix.sh` runs, per server and fsync mode, a fresh server, then for clients 1/10/50 and pipeline 1/16:
one calibration pass (discarded, `n = max(2000, 200*clients*pipeline)`), then three measured passes with
`n = 4 * calibrated rps` (clamped to 3000..4,000,000), so each pass lasts about 4 s. Points of one server
ran back to back (DistCache first, then Redis), not interleaved. Redis ran with its default
`auto-aof-rewrite-*` settings, so it may have rewritten its AOF during the `everysec`/`no` runs; DistCache
has no automatic rewrite.

CSV columns: server, appendfsync, clients, pipeline, pass, n, then redis-benchmark's
`"test","rps","avg_latency_ms","min_latency_ms","p50_latency_ms","p95_latency_ms","p99_latency_ms","max_latency_ms"`.

`crash.sh KIND MODE CONNS RUNS` (crash probe): per run, wipe the data dir, start the server (port 6493,
`appendonly yes`, given `appendfsync`), start the probe writer on CONNS connections, `docker kill -s KILL`
the server after 2, 3 or 4 s (`2 + run % 3`), restart the server on the same data, and check. The probe
(a small stdlib Go program, not in the repo) writes `SET p:<conn>:<i> <i>` sequentially per connection,
waits for `+OK`, and counts acknowledged writes; the checker MGETs keys 1..acked per connection and counts
missing ones, plus present keys beyond acked (applied but not acknowledged).

## SET matrix: summary

DistCache today (`dc`) and Redis 8.4.8 (`redis`):

| server | appendfsync | clients | pipeline | n | SET/s median (min-max) | p50 ms median (min-max) | p99 ms median (min-max) |
|---|---|---|---|---|---|---|---|
| dc | always | 1 | 1 | 5056 | 1,289 (1,285-1,300) | 0.759 (0.759-0.767) | 0.919 (0.911-0.983) |
| dc | always | 1 | 16 | 5428 | 1,364 (1,356-1,366) | 11.639 (11.575-11.711) | 14.351 (13.695-14.911) |
| dc | always | 10 | 1 | 5532 | 1,374 (1,369-1,376) | 7.167 (7.159-7.191) | 11.847 (11.239-12.255) |
| dc | always | 10 | 16 | 5560 | 1,379 (1,375-1,388) | 114.815 (114.111-115.327) | 129.215 (126.975-130.431) |
| dc | always | 50 | 1 | 5464 | 1,371 (1,365-1,375) | 32.463 (32.255-32.527) | 93.695 (92.671-95.487) |
| dc | always | 50 | 16 | 5520 | 1,379 (1,377-1,391) | 560.127 (559.615-563.711) | 738.815 (736.255-756.223) |
| dc | everysec | 1 | 1 | 117644 | 27,372 (26,768-27,506) | 0.031 (0.031-0.031) | 0.055 (0.055-0.063) |
| dc | everysec | 1 | 16 | 799996 | 165,666 (160,546-168,741) | 0.071 (0.071-0.071) | 0.271 (0.239-0.295) |
| dc | everysec | 10 | 1 | 275860 | 68,435 (65,509-69,312) | 0.087 (0.087-0.087) | 0.223 (0.183-0.247) |
| dc | everysec | 10 | 16 | 2461536 | 569,800 (545,674-576,607) | 0.207 (0.207-0.215) | 0.935 (0.927-0.999) |
| dc | everysec | 50 | 1 | 287768 | 70,290 (70,273-70,445) | 0.375 (0.375-0.375) | 0.575 (0.535-0.655) |
| dc | everysec | 50 | 16 | 2700420 | 677,649 (675,615-681,927) | 0.943 (0.943-0.943) | 3.871 (3.743-3.871) |
| dc | no | 1 | 1 | 112676 | 27,590 (26,917-27,766) | 0.031 (0.031-0.031) | 0.055 (0.055-0.055) |
| dc | no | 1 | 16 | 984612 | 155,500 (155,010-164,791) | 0.071 (0.071-0.079) | 0.303 (0.263-0.311) |
| dc | no | 10 | 1 | 285712 | 71,090 (70,251-71,392) | 0.087 (0.087-0.087) | 0.159 (0.159-0.167) |
| dc | no | 10 | 16 | 2461536 | 577,283 (573,918-583,026) | 0.215 (0.215-0.215) | 0.903 (0.895-0.911) |
| dc | no | 50 | 1 | 287768 | 69,610 (68,745-70,393) | 0.375 (0.375-0.383) | 0.599 (0.535-0.615) |
| dc | no | 50 | 16 | 2711864 | 677,291 (675,603-682,404) | 0.991 (0.983-0.991) | 3.751 (3.631-3.775) |
| redis | always | 1 | 1 | 5092 | 1,295 (1,283-1,310) | 0.759 (0.751-0.759) | 0.943 (0.943-0.951) |
| redis | always | 1 | 16 | 76188 | 19,587 (19,526-19,770) | 0.791 (0.783-0.791) | 1.039 (0.983-1.039) |
| redis | always | 10 | 1 | 25972 | 6,416 (6,353-6,503) | 1.535 (1.527-1.535) | 1.919 (1.903-1.959) |
| redis | always | 10 | 16 | 334200 | 83,261 (81,954-83,427) | 1.871 (1.855-1.895) | 2.375 (2.351-2.823) |
| redis | always | 50 | 1 | 112676 | 27,794 (27,685-27,959) | 1.775 (1.767-1.791) | 2.519 (2.455-2.759) |
| redis | always | 50 | 16 | 953800 | 171,579 (170,445-174,626) | 3.791 (3.751-4.127) | 8.375 (8.175-8.863) |
| redis | everysec | 1 | 1 | 125000 | 21,463 (21,302-22,657) | 0.039 (0.039-0.039) | 0.103 (0.095-0.111) |
| redis | everysec | 1 | 16 | 984612 | 292,347 (290,278-302,032) | 0.047 (0.047-0.047) | 0.079 (0.079-0.087) |
| redis | everysec | 10 | 1 | 400000 | 100,857 (99,305-101,343) | 0.063 (0.063-0.063) | 0.159 (0.151-0.159) |
| redis | everysec | 10 | 16 | 2509804 | 625,731 (585,856-628,395) | 0.239 (0.239-0.239) | 0.391 (0.351-0.455) |
| redis | everysec | 50 | 1 | 404040 | 98,330 (98,163-100,583) | 0.263 (0.255-0.263) | 0.479 (0.447-0.543) |
| redis | everysec | 50 | 16 | 2689072 | 662,823 (658,280-674,122) | 1.087 (1.079-1.095) | 1.895 (1.783-1.911) |
| redis | no | 1 | 1 | 121212 | 20,517 (16,840-21,262) | 0.039 (0.039-0.039) | 0.127 (0.079-0.175) |
| redis | no | 1 | 16 | 1066664 | 297,289 (294,336-303,290) | 0.047 (0.047-0.047) | 0.079 (0.079-0.079) |
| redis | no | 10 | 1 | 421052 | 102,821 (102,571-103,656) | 0.063 (0.063-0.063) | 0.151 (0.151-0.159) |
| redis | no | 10 | 16 | 2461536 | 613,390 (589,166-618,632) | 0.239 (0.239-0.239) | 0.399 (0.391-0.439) |
| redis | no | 50 | 1 | 373828 | 102,475 (99,027-102,898) | 0.255 (0.255-0.255) | 0.455 (0.447-0.535) |
| redis | no | 50 | 16 | 2735040 | 660,319 (634,875-669,205) | 1.087 (1.071-1.103) | 1.559 (1.503-1.951) |

Prototype (`proto`):

| server | appendfsync | clients | pipeline | n | SET/s median (min-max) | p50 ms median (min-max) | p99 ms median (min-max) |
|---|---|---|---|---|---|---|---|
| proto | always | 1 | 1 | 5060 | 1,266 (1,265-1,271) | 0.775 (0.775-0.775) | 0.967 (0.967-0.967) |
| proto | always | 1 | 16 | 75736 | 18,533 (18,533-18,716) | 0.815 (0.815-0.823) | 1.535 (1.511-1.575) |
| proto | always | 10 | 1 | 26228 | 6,627 (6,613-6,699) | 1.447 (1.431-1.447) | 1.831 (1.759-1.927) |
| proto | always | 10 | 16 | 396284 | 97,011 (96,303-97,392) | 1.575 (1.559-1.591) | 2.055 (2.023-2.151) |
| proto | always | 50 | 1 | 124608 | 30,798 (30,767-31,129) | 1.479 (1.455-1.479) | 2.023 (2.007-2.063) |
| proto | always | 50 | 16 | 1729728 | 426,567 (423,123-427,516) | 1.631 (1.631-1.639) | 4.583 (4.567-4.695) |
| proto | everysec | 1 | 1 | 112676 | 27,099 (26,834-27,623) | 0.031 (0.031-0.031) | 0.055 (0.055-0.055) |
| proto | everysec | 1 | 16 | 984612 | 171,597 (139,150-177,730) | 0.071 (0.071-0.079) | 0.247 (0.215-0.343) |
| proto | everysec | 10 | 1 | 275860 | 70,715 (68,215-70,733) | 0.087 (0.087-0.087) | 0.167 (0.167-0.207) |
| proto | everysec | 10 | 16 | 2133332 | 542,698 (532,537-558,467) | 0.215 (0.207-0.223) | 0.983 (0.975-1.023) |
| proto | everysec | 50 | 1 | 279720 | 67,370 (67,144-68,475) | 0.383 (0.375-0.383) | 0.887 (0.855-0.903) |
| proto | everysec | 50 | 16 | 2580644 | 623,950 (621,246-636,256) | 0.999 (0.991-0.999) | 4.327 (4.183-4.351) |
| proto | no | 1 | 1 | 91952 | 24,678 (24,096-25,048) | 0.039 (0.039-0.039) | 0.071 (0.071-0.079) |
| proto | no | 1 | 16 | 853332 | 215,982 (213,336-216,695) | 0.063 (0.063-0.063) | 0.127 (0.127-0.127) |
| proto | no | 10 | 1 | 266664 | 67,221 (66,235-67,476) | 0.087 (0.087-0.087) | 0.231 (0.231-0.239) |
| proto | no | 10 | 16 | 2031744 | 531,870 (520,027-532,707) | 0.231 (0.231-0.231) | 1.007 (0.991-1.047) |
| proto | no | 50 | 1 | 277776 | 65,053 (54,896-68,638) | 0.391 (0.375-0.439) | 1.287 (0.879-2.087) |
| proto | no | 50 | 16 | 2361620 | 626,760 (599,703-634,506) | 1.047 (1.031-1.079) | 4.319 (3.975-4.455) |

## SET matrix: raw CSV

```
dc,always,1,1,1,5056,"SET","1285.21","0.771","0.696","0.767","0.839","0.983","3.863"
dc,always,1,1,2,5056,"SET","1299.74","0.761","0.704","0.759","0.815","0.911","4.191"
dc,always,1,1,3,5056,"SET","1289.14","0.768","0.704","0.759","0.831","0.919","4.479"
dc,always,1,16,1,5428,"SET","1364.43","11.713","10.864","11.575","12.551","14.911","17.359"
dc,always,1,16,2,5428,"SET","1365.80","11.702","11.040","11.639","12.175","14.351","16.527"
dc,always,1,16,3,5428,"SET","1355.93","11.787","11.024","11.711","12.647","13.695","15.655"
dc,always,10,1,1,5532,"SET","1373.73","7.267","0.888","7.167","8.183","11.847","24.031"
dc,always,10,1,2,5532,"SET","1376.46","7.250","0.944","7.159","8.215","11.239","21.103"
dc,always,10,1,3,5532,"SET","1368.97","7.289","0.944","7.191","7.999","12.255","19.375"
dc,always,10,16,1,5560,"SET","1374.81","115.976","83.392","115.327","124.735","130.431","132.735"
dc,always,10,16,2,5560,"SET","1379.24","115.440","91.904","114.815","124.095","126.975","130.623"
dc,always,10,16,3,5560,"SET","1388.18","114.767","77.120","114.111","123.199","129.215","135.167"
dc,always,50,1,1,5464,"SET","1365.32","36.441","0.920","32.527","62.879","95.487","182.015"
dc,always,50,1,2,5464,"SET","1371.14","36.299","0.936","32.463","61.791","92.671","195.839"
dc,always,50,1,3,5464,"SET","1375.28","36.200","0.904","32.255","62.815","93.695","297.983"
dc,always,50,16,1,5520,"SET","1378.62","566.480","11.800","563.711","688.639","756.223","788.991"
dc,always,50,16,2,5520,"SET","1376.90","568.373","13.568","560.127","690.687","736.255","786.431"
dc,always,50,16,3,5520,"SET","1391.13","563.250","12.872","559.615","680.959","738.815","769.023"
dc,everysec,1,1,1,117644,"SET","26767.69","0.032","0.016","0.031","0.047","0.063","2.191"
dc,everysec,1,1,2,117644,"SET","27371.80","0.032","0.016","0.031","0.047","0.055","2.351"
dc,everysec,1,1,3,117644,"SET","27506.20","0.032","0.016","0.031","0.047","0.055","2.847"
dc,everysec,1,16,1,799996,"SET","160545.86","0.088","0.040","0.071","0.199","0.295","3.791"
dc,everysec,1,16,2,799996,"SET","165665.77","0.085","0.040","0.071","0.159","0.239","3.671"
dc,everysec,1,16,3,799996,"SET","168740.77","0.083","0.032","0.071","0.175","0.271","3.983"
dc,everysec,10,1,1,275860,"SET","68434.63","0.090","0.016","0.087","0.143","0.223","3.543"
dc,everysec,10,1,2,275860,"SET","65509.38","0.095","0.016","0.087","0.159","0.247","4.359"
dc,everysec,10,1,3,275860,"SET","69311.55","0.087","0.024","0.087","0.127","0.183","3.631"
dc,everysec,10,16,1,2461536,"SET","576607.19","0.258","0.032","0.207","0.615","0.927","7.351"
dc,everysec,10,16,2,2461536,"SET","545674.12","0.272","0.032","0.215","0.639","0.999","15.071"
dc,everysec,10,16,3,2461536,"SET","569800.00","0.261","0.032","0.207","0.623","0.935","7.247"
dc,everysec,50,1,1,287768,"SET","70273.02","0.374","0.024","0.375","0.495","0.655","4.415"
dc,everysec,50,1,2,287768,"SET","70445.04","0.371","0.048","0.375","0.479","0.575","4.271"
dc,everysec,50,1,3,287768,"SET","70290.18","0.370","0.040","0.375","0.471","0.535","3.983"
dc,everysec,50,16,1,2700420,"SET","675614.69","1.108","0.032","0.943","2.559","3.871","9.287"
dc,everysec,50,16,2,2700420,"SET","677649.19","1.108","0.032","0.943","2.567","3.871","9.855"
dc,everysec,50,16,3,2700420,"SET","681927.25","1.101","0.032","0.943","2.543","3.743","10.343"
dc,no,1,1,1,112676,"SET","27766.39","0.031","0.016","0.031","0.047","0.055","1.495"
dc,no,1,1,2,112676,"SET","27589.62","0.032","0.016","0.031","0.047","0.055","2.151"
dc,no,1,1,3,112676,"SET","26917.34","0.032","0.016","0.031","0.047","0.055","2.599"
dc,no,1,16,1,984612,"SET","164790.62","0.086","0.040","0.071","0.167","0.263","3.655"
dc,no,1,16,2,984612,"SET","155010.06","0.091","0.040","0.079","0.191","0.303","3.855"
dc,no,1,16,3,984612,"SET","155499.69","0.091","0.040","0.071","0.215","0.311","6.183"
dc,no,10,1,1,285712,"SET","71090.32","0.084","0.024","0.087","0.119","0.159","2.615"
dc,no,10,1,2,285712,"SET","70251.29","0.085","0.024","0.087","0.119","0.167","8.199"
dc,no,10,1,3,285712,"SET","71392.30","0.084","0.024","0.087","0.119","0.159","2.871"
dc,no,10,16,1,2461536,"SET","583026.06","0.258","0.032","0.215","0.607","0.895","3.959"
dc,no,10,16,2,2461536,"SET","573918.38","0.261","0.032","0.215","0.607","0.911","4.951"
dc,no,10,16,3,2461536,"SET","577283.31","0.260","0.032","0.215","0.615","0.903","5.263"
dc,no,50,1,1,287768,"SET","68745.34","0.380","0.032","0.383","0.487","0.599","6.183"
dc,no,50,1,2,287768,"SET","70393.35","0.370","0.040","0.375","0.471","0.535","3.743"
dc,no,50,1,3,287768,"SET","69610.06","0.376","0.040","0.375","0.487","0.615","3.759"
dc,no,50,16,1,2711864,"SET","682403.62","1.125","0.032","0.991","2.519","3.631","8.007"
dc,no,50,16,2,2711864,"SET","677290.69","1.132","0.032","0.991","2.551","3.775","9.031"
dc,no,50,16,3,2711864,"SET","675603.38","1.129","0.032","0.983","2.535","3.751","10.439"
redis,always,1,1,1,5092,"SET","1283.27","0.771","0.696","0.759","0.855","0.951","4.263"
redis,always,1,1,2,5092,"SET","1310.34","0.756","0.696","0.751","0.823","0.943","1.911"
redis,always,1,1,3,5092,"SET","1295.02","0.764","0.696","0.759","0.839","0.943","4.439"
redis,always,1,16,1,76188,"SET","19769.59","0.800","0.712","0.783","0.903","1.039","4.535"
redis,always,1,16,2,76188,"SET","19586.63","0.807","0.720","0.791","0.903","0.983","4.143"
redis,always,1,16,3,76188,"SET","19526.40","0.810","0.712","0.791","0.903","1.039","11.783"
redis,always,10,1,1,25972,"SET","6416.01","1.531","0.752","1.527","1.775","1.903","5.567"
redis,always,10,1,2,25972,"SET","6353.23","1.544","0.768","1.535","1.767","1.959","4.623"
redis,always,10,1,3,25972,"SET","6502.75","1.511","0.744","1.535","1.727","1.919","5.119"
redis,always,10,16,1,334200,"SET","81953.90","1.921","0.936","1.895","2.143","2.823","6.223"
redis,always,10,16,2,334200,"SET","83260.59","1.889","0.880","1.871","2.079","2.351","5.079"
redis,always,10,16,3,334200,"SET","83426.86","1.884","0.936","1.855","2.079","2.375","11.311"
redis,always,50,1,1,112676,"SET","27684.52","1.716","0.952","1.767","2.199","2.759","7.343"
redis,always,50,1,2,112676,"SET","27793.79","1.713","0.960","1.775","2.239","2.519","7.175"
redis,always,50,1,3,112676,"SET","27959.30","1.703","0.928","1.791","2.127","2.455","5.967"
redis,always,50,16,1,953800,"SET","174626.14","4.380","1.064","3.791","7.495","8.863","13.639"
redis,always,50,16,2,953800,"SET","171579.06","4.458","1.080","4.127","7.183","8.175","12.007"
redis,always,50,16,3,953800,"SET","170444.59","4.469","0.968","3.751","7.359","8.375","12.655"
redis,everysec,1,1,1,125000,"SET","21301.98","0.040","0.016","0.039","0.079","0.111","1.231"
redis,everysec,1,1,2,125000,"SET","22657.24","0.039","0.016","0.039","0.071","0.095","1.479"
redis,everysec,1,1,3,125000,"SET","21462.91","0.041","0.016","0.039","0.079","0.103","0.743"
redis,everysec,1,16,1,984612,"SET","290278.31","0.049","0.032","0.047","0.063","0.079","5.103"
redis,everysec,1,16,2,984612,"SET","292346.78","0.049","0.032","0.047","0.071","0.087","4.423"
redis,everysec,1,16,3,984612,"SET","302031.91","0.047","0.032","0.047","0.063","0.079","0.535"
redis,everysec,10,1,1,400000,"SET","101342.79","0.064","0.016","0.063","0.095","0.159","4.831"
redis,everysec,10,1,2,400000,"SET","99304.87","0.066","0.024","0.063","0.103","0.159","0.495"
redis,everysec,10,1,3,400000,"SET","100857.28","0.064","0.024","0.063","0.095","0.151","4.687"
redis,everysec,10,16,1,2509804,"SET","585856.25","0.250","0.064","0.239","0.351","0.455","72.959"
redis,everysec,10,16,2,2509804,"SET","628394.62","0.234","0.080","0.239","0.303","0.351","6.471"
redis,everysec,10,16,3,2509804,"SET","625731.19","0.235","0.064","0.239","0.303","0.391","6.855"
redis,everysec,50,1,1,404040,"SET","98330.49","0.275","0.080","0.263","0.375","0.543","5.471"
redis,everysec,50,1,2,404040,"SET","98163.26","0.271","0.088","0.263","0.351","0.447","2.631"
redis,everysec,50,1,3,404040,"SET","100582.52","0.267","0.080","0.255","0.375","0.479","6.383"
redis,everysec,50,16,1,2689072,"SET","674121.81","1.086","0.296","1.079","1.367","1.783","9.415"
redis,everysec,50,16,2,2689072,"SET","662822.75","1.103","0.472","1.087","1.407","1.911","17.279"
redis,everysec,50,16,3,2689072,"SET","658279.56","1.112","0.504","1.095","1.423","1.895","15.679"
redis,no,1,1,1,121212,"SET","20516.59","0.042","0.016","0.039","0.087","0.127","1.647"
redis,no,1,1,2,121212,"SET","16839.68","0.051","0.016","0.039","0.119","0.175","1.575"
redis,no,1,1,3,121212,"SET","21261.53","0.041","0.016","0.039","0.071","0.079","4.671"
redis,no,1,16,1,1066664,"SET","294335.53","0.048","0.032","0.047","0.063","0.079","17.903"
redis,no,1,16,2,1066664,"SET","303290.31","0.047","0.032","0.047","0.063","0.079","5.231"
redis,no,1,16,3,1066664,"SET","297288.75","0.048","0.032","0.047","0.063","0.079","19.039"
redis,no,10,1,1,421052,"SET","102570.52","0.064","0.024","0.063","0.095","0.151","0.567"
redis,no,10,1,2,421052,"SET","102821.01","0.064","0.024","0.063","0.095","0.151","0.503"
redis,no,10,1,3,421052,"SET","103656.34","0.065","0.024","0.063","0.095","0.159","4.663"
redis,no,10,16,1,2461536,"SET","613390.50","0.239","0.056","0.239","0.311","0.399","27.551"
redis,no,10,16,2,2461536,"SET","618631.81","0.238","0.072","0.239","0.311","0.391","27.455"
redis,no,10,16,3,2461536,"SET","589166.12","0.249","0.064","0.239","0.351","0.439","51.359"
redis,no,50,1,1,373828,"SET","102474.78","0.262","0.080","0.255","0.351","0.455","1.031"
redis,no,50,1,2,373828,"SET","102897.88","0.261","0.080","0.255","0.351","0.447","1.063"
redis,no,50,1,3,373828,"SET","99027.28","0.274","0.080","0.255","0.383","0.535","7.647"
redis,no,50,16,1,2735040,"SET","669204.81","1.095","0.296","1.071","1.335","1.503","53.119"
redis,no,50,16,2,2735040,"SET","634874.62","1.153","0.368","1.103","1.415","1.951","58.943"
redis,no,50,16,3,2735040,"SET","660318.62","1.107","0.376","1.087","1.359","1.559","51.999"
DONE
```

```
proto,always,1,1,1,5060,"SET","1271.04","0.779","0.704","0.775","0.847","0.967","4.447"
proto,always,1,1,2,5060,"SET","1265.00","0.783","0.712","0.775","0.847","0.967","4.287"
proto,always,1,1,3,5060,"SET","1266.27","0.782","0.712","0.775","0.847","0.967","2.815"
proto,always,1,16,1,75736,"SET","18532.91","0.853","0.736","0.815","0.959","1.575","8.223"
proto,always,1,16,2,75736,"SET","18532.91","0.853","0.736","0.823","0.967","1.535","3.927"
proto,always,1,16,3,75736,"SET","18716.09","0.845","0.744","0.815","0.951","1.511","4.239"
proto,always,10,1,1,26228,"SET","6613.21","1.465","0.808","1.447","1.631","1.927","5.079"
proto,always,10,1,2,26228,"SET","6626.58","1.460","0.952","1.447","1.623","1.831","5.607"
proto,always,10,1,3,26228,"SET","6699.36","1.445","0.808","1.431","1.607","1.759","4.807"
proto,always,10,16,1,396284,"SET","97010.52","1.602","0.856","1.575","1.783","2.023","5.335"
proto,always,10,16,2,396284,"SET","96303.29","1.617","0.816","1.591","1.775","2.055","5.495"
proto,always,10,16,3,396284,"SET","97391.99","1.591","0.808","1.559","1.775","2.151","8.583"
proto,always,50,1,1,124608,"SET","30797.82","1.492","0.840","1.479","1.743","2.023","5.591"
proto,always,50,1,2,124608,"SET","30767.41","1.494","0.832","1.479","1.759","2.063","5.247"
proto,always,50,1,3,124608,"SET","31128.65","1.474","0.896","1.455","1.735","2.007","5.183"
proto,always,50,16,1,1729728,"SET","423123.31","1.723","1.024","1.639","2.127","4.583","7.287"
proto,always,50,16,2,1729728,"SET","427515.56","1.703","0.944","1.631","2.007","4.567","9.231"
proto,always,50,16,3,1729728,"SET","426566.72","1.711","0.872","1.631","2.031","4.695","6.951"
proto,everysec,1,1,1,112676,"SET","26834.01","0.032","0.016","0.031","0.047","0.055","1.775"
proto,everysec,1,1,2,112676,"SET","27098.61","0.032","0.016","0.031","0.047","0.055","3.671"
proto,everysec,1,1,3,112676,"SET","27623.44","0.031","0.016","0.031","0.039","0.055","3.847"
proto,everysec,1,16,1,984612,"SET","171597.08","0.082","0.032","0.071","0.151","0.247","3.767"
proto,everysec,1,16,2,984612,"SET","177729.97","0.079","0.032","0.071","0.127","0.215","4.151"
proto,everysec,1,16,3,984612,"SET","139149.80","0.101","0.032","0.079","0.255","0.343","3.879"
proto,everysec,10,1,1,275860,"SET","70733.33","0.084","0.024","0.087","0.119","0.167","7.671"
proto,everysec,10,1,2,275860,"SET","70715.20","0.084","0.024","0.087","0.119","0.167","3.463"
proto,everysec,10,1,3,275860,"SET","68214.63","0.089","0.016","0.087","0.135","0.207","3.551"
proto,everysec,10,16,1,2133332,"SET","558467.00","0.265","0.032","0.207","0.639","0.975","5.983"
proto,everysec,10,16,2,2133332,"SET","542697.56","0.274","0.032","0.215","0.655","0.983","6.591"
proto,everysec,10,16,3,2133332,"SET","532537.19","0.278","0.032","0.223","0.663","1.023","4.631"
proto,everysec,50,1,1,279720,"SET","68474.91","0.390","0.024","0.375","0.575","0.855","3.543"
proto,everysec,50,1,2,279720,"SET","67369.95","0.396","0.024","0.383","0.583","0.887","4.863"
proto,everysec,50,1,3,279720,"SET","67143.55","0.397","0.032","0.383","0.591","0.903","3.711"
proto,everysec,50,16,1,2580644,"SET","621246.06","1.192","0.040","0.999","2.767","4.327","26.191"
proto,everysec,50,16,2,2580644,"SET","623949.69","1.193","0.032","0.999","2.767","4.351","14.359"
proto,everysec,50,16,3,2580644,"SET","636256.38","1.174","0.032","0.991","2.719","4.183","14.695"
proto,no,1,1,1,91952,"SET","24678.47","0.035","0.016","0.039","0.055","0.071","2.639"
proto,no,1,1,2,91952,"SET","25048.21","0.034","0.016","0.039","0.055","0.071","2.199"
proto,no,1,1,3,91952,"SET","24096.44","0.036","0.016","0.039","0.055","0.079","2.519"
proto,no,1,16,1,853332,"SET","215981.78","0.066","0.040","0.063","0.095","0.127","3.063"
proto,no,1,16,2,853332,"SET","213336.00","0.066","0.040","0.063","0.095","0.127","4.759"
proto,no,1,16,3,853332,"SET","216694.77","0.066","0.040","0.063","0.095","0.127","3.255"
proto,no,10,1,1,266664,"SET","67475.71","0.090","0.016","0.087","0.135","0.231","4.015"
proto,no,10,1,2,266664,"SET","66235.47","0.092","0.016","0.087","0.143","0.231","3.647"
proto,no,10,1,3,266664,"SET","67220.57","0.091","0.024","0.087","0.135","0.239","3.031"
proto,no,10,16,1,2031744,"SET","531870.19","0.282","0.032","0.231","0.663","1.007","5.415"
proto,no,10,16,2,2031744,"SET","532706.88","0.281","0.032","0.231","0.663","0.991","4.447"
proto,no,10,16,3,2031744,"SET","520026.62","0.288","0.032","0.231","0.679","1.047","4.391"
proto,no,50,1,1,277776,"SET","68637.51","0.390","0.032","0.375","0.575","0.879","5.031"
proto,no,50,1,2,277776,"SET","65052.93","0.431","0.016","0.391","0.791","1.287","15.511"
proto,no,50,1,3,277776,"SET","54896.44","0.560","0.024","0.439","1.287","2.087","12.567"
proto,no,50,16,1,2361620,"SET","634506.19","1.206","0.032","1.047","2.719","3.975","9.799"
proto,no,50,16,2,2361620,"SET","626760.12","1.207","0.032","1.031","2.727","4.319","13.543"
proto,no,50,16,3,2361620,"SET","599703.44","1.263","0.040","1.079","2.879","4.455","13.503"
DONE
```

## Crash probe: raw

```
$ for spec in "dc always 1 5" "dc everysec 1 5" "dc no 1 5" "dc everysec 50 5" "dc no 50 5" \
    "redis always 1 5" "redis everysec 1 5" "redis everysec 50 5" "proto always 1 5" "proto always 50 5"; do
    ./crash.sh $spec; done
77M	/home/server/distcache-ci/dur
dc,always,conns=1,run=1,acked=3359 missing=0 applied_unacked=1
dc,always,conns=1,run=2,acked=4978 missing=0 applied_unacked=0
dc,always,conns=1,run=3,acked=2173 missing=0 applied_unacked=1
dc,always,conns=1,run=4,acked=3728 missing=0 applied_unacked=1
dc,always,conns=1,run=5,acked=4837 missing=0 applied_unacked=1
dc,everysec,conns=1,run=1,acked=75674 missing=1 applied_unacked=0
dc,everysec,conns=1,run=2,acked=97897 missing=0 applied_unacked=0
dc,everysec,conns=1,run=3,acked=47746 missing=1 applied_unacked=0
dc,everysec,conns=1,run=4,acked=81476 missing=0 applied_unacked=0
dc,everysec,conns=1,run=5,acked=110482 missing=0 applied_unacked=0
dc,no,conns=1,run=1,acked=82296 missing=0 applied_unacked=0
dc,no,conns=1,run=2,acked=112599 missing=0 applied_unacked=0
dc,no,conns=1,run=3,acked=54347 missing=0 applied_unacked=0
dc,no,conns=1,run=4,acked=73090 missing=0 applied_unacked=0
dc,no,conns=1,run=5,acked=99029 missing=0 applied_unacked=0
dc,everysec,conns=50,run=1,acked=467274 missing=0 applied_unacked=0
dc,everysec,conns=50,run=2,acked=571287 missing=9 applied_unacked=0
dc,everysec,conns=50,run=3,acked=293826 missing=0 applied_unacked=0
dc,everysec,conns=50,run=4,acked=449917 missing=32 applied_unacked=0
dc,everysec,conns=50,run=5,acked=626555 missing=94 applied_unacked=0
dc,no,conns=50,run=1,acked=445122 missing=11 applied_unacked=0
dc,no,conns=50,run=2,acked=598775 missing=0 applied_unacked=0
dc,no,conns=50,run=3,acked=296043 missing=5 applied_unacked=1
dc,no,conns=50,run=4,acked=461748 missing=0 applied_unacked=0
dc,no,conns=50,run=5,acked=621857 missing=0 applied_unacked=0
redis,always,conns=1,run=1,acked=2764 missing=0 applied_unacked=1
redis,always,conns=1,run=2,acked=4061 missing=0 applied_unacked=1
redis,always,conns=1,run=3,acked=2239 missing=0 applied_unacked=1
redis,always,conns=1,run=4,acked=2827 missing=0 applied_unacked=1
redis,always,conns=1,run=5,acked=3648 missing=0 applied_unacked=1
redis,everysec,conns=1,run=1,acked=63804 missing=0 applied_unacked=0
redis,everysec,conns=1,run=2,acked=94014 missing=0 applied_unacked=0
redis,everysec,conns=1,run=3,acked=53019 missing=0 applied_unacked=0
redis,everysec,conns=1,run=4,acked=75004 missing=0 applied_unacked=0
redis,everysec,conns=1,run=5,acked=93842 missing=0 applied_unacked=0
redis,everysec,conns=50,run=1,acked=287500 missing=0 applied_unacked=0
redis,everysec,conns=50,run=2,acked=349090 missing=0 applied_unacked=23
redis,everysec,conns=50,run=3,acked=185832 missing=0 applied_unacked=22
redis,everysec,conns=50,run=4,acked=252841 missing=0 applied_unacked=1
redis,everysec,conns=50,run=5,acked=360256 missing=0 applied_unacked=1
proto,always,conns=1,run=1,acked=2606 missing=0 applied_unacked=1
proto,always,conns=1,run=2,acked=3362 missing=0 applied_unacked=1
proto,always,conns=1,run=3,acked=2336 missing=0 applied_unacked=1
proto,always,conns=1,run=4,acked=3567 missing=0 applied_unacked=1
proto,always,conns=1,run=5,acked=4473 missing=0 applied_unacked=1
proto,always,conns=50,run=1,acked=82560 missing=0 applied_unacked=38
proto,always,conns=50,run=2,acked=111648 missing=0 applied_unacked=17
proto,always,conns=50,run=3,acked=42719 missing=0 applied_unacked=20
proto,always,conns=50,run=4,acked=56445 missing=0 applied_unacked=1
proto,always,conns=50,run=5,acked=57852 missing=0 applied_unacked=45
```

## WAITAOF and replicas

`redisfacts.sh` / `dcfacts.sh` run the same probes against Redis 8.4.8 and DistCache today (port 6495,
replica on 6496). The timing probe is:

```
docker run --rm --network host redis:8.4.8 sh -c 's=$(date +%s%N); \
  r=$(printf "SET k3 v\r\nWAITAOF 1 0 3000\r\n" | redis-cli -p 6495 | tr "\n" " "); \
  e=$(date +%s%N); echo "$r in $(( (e - s) / 1000 )) us"'
```

so the time includes redis-cli start-up (a few ms) but not container start.

Redis 8.4.8:
```
appendfsync always: SET + WAITAOF 1 0 3000 -> OK 1 0  in 4912 us
appendfsync always: SET + WAITAOF 1 0 3000 -> OK 1 0  in 4722 us
appendfsync always: SET + WAITAOF 1 0 3000 -> OK 1 0  in 4724 us
appendfsync everysec: SET + WAITAOF 1 0 3000 -> OK 1 0  in 817539 us
appendfsync everysec: SET + WAITAOF 1 0 3000 -> OK 1 0  in 831920 us
appendfsync everysec: SET + WAITAOF 1 0 3000 -> OK 1 0  in 805544 us
appendfsync no: SET + WAITAOF 1 0 3000 -> OK 0 0  in 3069706 us
appendfsync no: SET + WAITAOF 1 0 3000 -> OK 0 0  in 3037571 us
appendfsync no: SET + WAITAOF 1 0 3000 -> OK 0 0  in 3031647 us
WAITAOF 0 0 0 with no prior write: 1 0
WAITAOF 0 1 100 (no replicas): 1 0
WAITAOF in MULTI: OK QUEUED 1 0
WAITAOF 1 0 0 with appendonly no: ERR WAITAOF cannot be used when numlocal is set but appendonly is disabled.
WAITAOF 0 0 0 with appendonly no: 0 0
WAITAOF on replica: ERR WAITAOF cannot be used with replica instances. Please also note that writes to replicas are just local and are not propagated.
```
(A first run gave 0.76-0.79 s for `everysec` and the same results otherwise. Its replica probes used a
1000/500 ms timeout and returned 0 replicas even with the replica's AOF on, because the replica's FACK
arrives about 1 s later; `replfacts.sh` below repeats them with 5 s.)

DistCache today:
```
appendfsync always: SET + WAITAOF 1 0 3000 -> OK 1 0  in 9358 us
appendfsync always: SET + WAITAOF 1 0 3000 -> OK 1 0  in 10787 us
appendfsync always: SET + WAITAOF 1 0 3000 -> OK 1 0  in 13786 us
appendfsync everysec: SET + WAITAOF 1 0 3000 -> OK 1 0  in 10774 us
appendfsync everysec: SET + WAITAOF 1 0 3000 -> OK 1 0  in 15402 us
appendfsync everysec: SET + WAITAOF 1 0 3000 -> OK 1 0  in 17709 us
appendfsync no: SET + WAITAOF 1 0 3000 -> OK 1 0  in 5785 us
appendfsync no: SET + WAITAOF 1 0 3000 -> OK 1 0  in 13395 us
appendfsync no: SET + WAITAOF 1 0 3000 -> OK 1 0  in 7159 us
WAITAOF 0 0 0 with no prior write: 1 0
WAITAOF 0 1 100 (no replicas): 1 0
WAITAOF in MULTI: OK QUEUED 1 0
WAITAOF 1 0 0 with appendonly no: ERR WAITAOF cannot be used when numlocal is set but appendonly is disabled.
WAITAOF 0 0 0 with appendonly no: 0 0
WAITAOF on replica: 1 0
```

`replfacts.sh redis|dc`: master `appendonly yes`, `appendfsync always`; one replica with the AOF settings
shown; `SET r 1` + `WAITAOF 0 1 5000` three times, then `SET` + `WAIT 1 5000`. Times include `docker run`
of the client (about 180 ms).

```
redis replica appendonly=yes appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (1106 ms incl. docker)
redis replica appendonly=yes appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (1001 ms incl. docker)
redis replica appendonly=yes appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (1005 ms incl. docker)
redis replica appendonly=yes: SET + WAIT 1 5000 -> OK 1 
redis replica appendonly=yes appendfsync=always: SET + WAITAOF 0 1 5000 -> OK 1 1  (197 ms incl. docker)
redis replica appendonly=yes appendfsync=always: SET + WAITAOF 0 1 5000 -> OK 1 1  (177 ms incl. docker)
redis replica appendonly=yes appendfsync=always: SET + WAITAOF 0 1 5000 -> OK 1 1  (177 ms incl. docker)
redis replica appendonly=yes: SET + WAIT 1 5000 -> OK 1 
redis replica appendonly=no appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 0  (5243 ms incl. docker)
redis replica appendonly=no appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 0  (5206 ms incl. docker)
redis replica appendonly=no appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 0  (5239 ms incl. docker)
redis replica appendonly=no: SET + WAIT 1 5000 -> OK 1 
dc replica appendonly=yes appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (194 ms incl. docker)
dc replica appendonly=yes appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (183 ms incl. docker)
dc replica appendonly=yes appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (185 ms incl. docker)
dc replica appendonly=yes: SET + WAIT 1 5000 -> OK 1 
dc replica appendonly=yes appendfsync=always: SET + WAITAOF 0 1 5000 -> OK 1 1  (199 ms incl. docker)
dc replica appendonly=yes appendfsync=always: SET + WAITAOF 0 1 5000 -> OK 1 1  (192 ms incl. docker)
dc replica appendonly=yes appendfsync=always: SET + WAITAOF 0 1 5000 -> OK 1 1  (188 ms incl. docker)
dc replica appendonly=yes: SET + WAIT 1 5000 -> OK 1 
dc replica appendonly=no appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (191 ms incl. docker)
dc replica appendonly=no appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (191 ms incl. docker)
dc replica appendonly=no appendfsync=everysec: SET + WAITAOF 0 1 5000 -> OK 1 1  (181 ms incl. docker)
dc replica appendonly=no: SET + WAIT 1 5000 -> OK 1
```

## Snapshot, then appendonly at startup

```
# both servers: start with appendonly no; SET a 1; SAVE; SHUTDOWN NOSAVE
# restart with appendonly yes; GET a; SET b 2; docker kill -s KILL; restart with appendonly yes
Redis 8.4.8:     a after enabling: (nil)   after kill+restart: a=(nil) b=2
DistCache today: a after enabling: 1       after kill+restart: a=(nil) b=2
Redis 8.4.8 appendonlydir: appendonly.aof.1.base.rdb (88 B), appendonly.aof.1.incr.aof (50 B),
  appendonly.aof.manifest (102 B):
    file appendonly.aof.1.base.rdb seq 1 type b
    file appendonly.aof.1.incr.aof seq 1 type i startoffset 0
DistCache dir: appendonly.aof (50 B), dump.dcs (23 B)
```

The same DistCache sequence was also reproduced on macOS with a local build (`a=` empty after the second
restart).

## INFO persistence

Redis 8.4.8, `appendonly yes`:
```
loading async_loading current_cow_peak current_cow_size current_cow_size_age current_fork_perc
current_save_keys_processed current_save_keys_total rdb_changes_since_last_save rdb_bgsave_in_progress
rdb_last_save_time rdb_last_bgsave_status rdb_last_bgsave_time_sec rdb_current_bgsave_time_sec rdb_saves
rdb_saves_consecutive_failures rdb_last_cow_size rdb_last_load_keys_expired rdb_last_load_keys_loaded
aof_enabled aof_rewrite_in_progress aof_rewrite_scheduled aof_last_rewrite_time_sec
aof_current_rewrite_time_sec aof_last_bgrewrite_status aof_rewrites aof_rewrites_consecutive_failures
aof_last_write_status aof_last_cow_size module_fork_in_progress module_fork_last_cow_size aof_current_size
aof_base_size aof_pending_rewrite aof_buffer_length aof_pending_bio_fsync aof_delayed_fsync
```
With `appendonly no` the `aof_*` fields stop at `aof_last_cow_size` (only `aof_*` lines were captured
in that case).

DistCache today, `appendonly yes`:
```
loading async_loading current_cow_peak rdb_changes_since_last_save rdb_bgsave_in_progress
rdb_last_save_time rdb_last_bgsave_status rdb_last_bgsave_time_sec aof_enabled aof_rewrite_in_progress
aof_rewrite_scheduled aof_last_bgrewrite_status aof_rewrites aof_current_size snapshot_format
```
DistCache also prints `aof_current_size` with the AOF off.

## Rewrite stall

`stall.sh dc|redis`: `appendfsync everysec`; fill with
`redis-benchmark -t set -n 2000000 -r 2000000 -d 100 -c 50 -P 16`; `BGREWRITEAOF`; wait 20 s; then
`bench.sh PORT 10 1 800000` twice, the second with `BGREWRITEAOF` sent 3 s in. One run each.

```
dc dbsize=1264367 aof_size=aof_current_size:150459691
dc quiet: "SET","67550.45","0.090","0.016","0.087","0.135","0.215","9.287"
dc with BGREWRITEAOF: "SET","64526.54","0.097","0.016","0.087","0.135","0.215","385.279"
dc rewrites: aof_last_bgrewrite_status:ok aof_rewrites:2
redis dbsize=1264302 aof_size=aof_current_size:151716337
redis quiet: "SET","98207.71","0.068","0.024","0.063","0.111","0.167","3.735"
redis with BGREWRITEAOF: "SET","101240.20","0.065","0.024","0.063","0.103","0.167","7.559"
redis rewrites: aof_last_bgrewrite_status:ok aof_rewrites:4
```

The last column is max latency in ms. Redis counted 4 rewrites: the manual ones plus automatic ones
triggered by its default `auto-aof-rewrite-percentage` during the fill.

## Not measured

- Power loss (only process kills).
- `appendonly no` baseline for the same matrix.
- GET or mixed read/write load under the prototype (reads would wait under the read-visibility rule
  proposed in the spec; the prototype does not implement it).
- Encryption at rest (not implemented yet).

