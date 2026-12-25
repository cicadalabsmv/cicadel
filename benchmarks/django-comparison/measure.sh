#!/bin/zsh
# Usage: measure.sh NAME URL PID — prints idle RSS of the process tree, ab results, RSS after load.
name=$1 url=$2 pid=$3
rss() { local total=0; for p in $pid $(pgrep -P $pid); do r=$(ps -o rss= -p $p 2>/dev/null); total=$((total + ${r:-0})); done; echo $((total/1024)); }
echo "$name idle_rss_mb=$(rss)"
ab -q -n 300 -c 8 $url > /dev/null 2>&1
out=$(ab -q -n 5000 -c 16 $url 2>&1)
echo "$out" | grep -E "Requests per second|Failed requests|Non-2xx" | sed "s/^/$name /"
echo "$out" | grep -E "^ +50%|^ +99%" | sed "s/^/$name /"
echo "$name loaded_rss_mb=$(rss)"
