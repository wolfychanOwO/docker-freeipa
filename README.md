# FreeIPA server container
Контейнер FreeIPA на базе образа Altlinux.

## Переменные для сборки образа

1. `ROOTFS_REPO_URL` - адрес репозитория, где лежит архив с корневой файловой системой

1. `ROOTFS_NAME` - имя архива с корневой файловой системой

1. `BASE_VERSION` - версия базовой ОС `c10f2`

1. `IMAGE_NAME` - имя образа `freeipa-alt`

1. `REPO_URL` - репозиторий для готового docker образа

1. `REPO_USER` - имя пользователя для загрузки docker образа в репозиторий `freeipa-gitlab-ci`

1. `REPO_USER_PASS` - пароль пользователя для заливки docker образа в репозиторий

1. `AWX_WEBHOOK_DEPLOY_SERVER_URL` - адрес для уведомления AWX о запуске задачи по обновлению собранных образов на ВМ (template в awx `freeipa-gitlab-ci-update`)

1. `AWX_WEBHOOK_DEPLOY_SERVER_KEY` - ключ для отправки уведомлений в AWX

## Building FreeIPA server image

    docker build -t freeipa-server -f Dockerfile.altlinux-systemd

## Running FreeIPA server container

Запуск контейнера осуществляется при помощи docker-compose. Необходимо обращать внимание на имя образа в файле docker-compose.yml

Точка монтирования volume'ов внутри контейнера -  `/data`.Перед запуском необходимо создать директории на хосте

    mkdir -p /data/freeipa-data

Запуск контейнера

    docker-compose up -d

При установке не через роль необходимо вручную сгенерировать файл ipa-server-install-options или
ipa-replica-install-options и поместить в директорию /data/freeipa-data.

Скрипт reset.sh нужен для тестирования и отладки. При его запуске удаляется контейнер, удаляется содержимое /data/freeipa-data
и запускается новый контейнер.

Установщик FreeIPA требует выставленный параметр sysctl

    net.ipv6.conf.all.disable_ipv6=0

## Debugging

Для дебага необходимо:

- Установить в файле docker-compose переменную DEBUG_TRACE=1

- Установить переменную окружения DEBUG_NO_EXIT=1, чтобы контейнер остался в рабочем состоянии при 
  неудачной установке. В таком состоянии можно зайти в shell оболочку и произвести диагностику.
