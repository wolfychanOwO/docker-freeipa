#!/bin/bash

docker-compose -f /root/docker-freeipa-altlinux/docker-compose.yaml down && docker rm --force freeipa && docker prune volumes --force
rm -rf /data/freeipa-data/*
cp -av /data/ipa-server-install-options /data/freeipa-data
docker-compose -f /root/docker-freeipa-altlinux/docker-compose.yaml up -d
docker logs -f freeipa
