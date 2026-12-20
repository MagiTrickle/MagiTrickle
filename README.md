<p align="center">
  <img src="https://raw.githubusercontent.com/MagiTrickle/MagiTrickle/develop/img/logo256.png" alt="MagiTrickle logo"/>
</p>

MagiTrickle
=======

## Назначение

MagiTrickle (произносится как *Мэджитрикл*) – утилита для точечной маршрутизации сетевого трафика по заданным доменным именам. Представляет собой установочный пакет, устанавливаемый в дополнение к операционной системе маршрутизатора.

<p align="center">
  <img src="https://raw.githubusercontent.com/MagiTrickle/MagiTrickle/develop/img/main_screenshot.png" alt="MagiTrickle Screenshot"/>
</p>

Принцип работы основан на подмене основного DNS-сервера через промежуточный компонент без его отключения. Это позволяет перехватывать входящие DNS-запросы, кешировать ответы и сопоставлять IP-адреса с доменными именами. Благодаря этому становится возможной маршрутизация трафика без необходимости очистки DNS-кэша на стороне клиентов. Очистка кэша требуется только при запуске или перезапуске сервиса MagiTrickle, поскольку в этот момент кэш ещё не прогрет, и маршрутизация невозможна до первого запроса к нужному домену.

## Установка (Entware)

1. Добавление репозитория в пакетный менеджер:
```shell
wget -qO- http://bin.magitrickle.dev/packages/add_repo.sh | sh
```
2. Установка пакета:
```shell
opkg update && opkg install magitrickle
```
3. Запуск пакета:
```shell
/opt/etc/init.d/S99magitrickle start
```

Дальнейшее обновление можно осуществлять с помощью:
```shell
opkg update && opkg install magitrickle
/opt/etc/init.d/S99magitrickle restart
```

## Установка (OpenWrt >= 25.12.X)

1. Добавление репозитория в пакетный менеджер:
```shell
wget -qO- http://bin.magitrickle.dev/packages/add_repo.sh | sh
```
2. Установка пакета:
```shell
apk update && apk add magitrickle
```
3. Запуск пакета:
```shell
service magitrickle start
```

Дальнейшее обновление можно осуществлять с помощью:
```shell
apk update && apk add magitrickle
service magitrickle restart
```

## Установка (OpenWrt <= 24.10.X)

1. Добавление репозитория в пакетный менеджер:
```shell
wget -qO- http://bin.magitrickle.dev/packages/add_repo.sh | sh
```
2. Установка пакета:
```shell
opkg update && opkg install magitrickle
```
3. Запуск пакета:
```shell
service magitrickle start
```

Дальнейшее обновление можно осуществлять с помощью:
```shell
opkg update && opkg install magitrickle
service magitrickle restart
```

## Описание типов правил

### Namespace (Именное пространство)

Охватывает указанный домен и все его поддомены.

Например, при записи `example.com` будут обрабатываться:
```
✅ example.com
✅ sub.example.com
✅ sub.sub.example.com
❌ anotherexample.com
❌ example.net
```

### Wildcard (Подстановочный шаблон)

Шаблон с `*` и `?` — позволяет задавать гибкие условия:
- `*` — любое количество любых символов
- `?` — ровно один любой символ

Например, при записи `*example.com` будут обрабатываться:
```
✅ example.com
✅ sub.example.com
✅ sub.sub.example.com
✅ anotherexample.com
❌ example.net
```

### Domain (Точный домен)

Правило применяется только к строго указанному домену, без поддоменов.

Например, при записи `sub.example.com` будут обрабатываться:
```
❌ example.com
✅ sub.example.com
❌ sub.sub.example.com
❌ anotherexample.com
❌ example.net
```

### RegExp (Регулярное выражение)

Для опытных пользователей. Используется парсер [dlclark/regexp2](https://github.com/dlclark/regexp2).

Например, при записи `^[a-z]*example\.com$` будут обрабатываться:
```
✅ example.com
❌ sub.example.com
❌ sub.sub.example.com
✅ anotherexample.com
❌ example.net
```

## Fake IP (экспериментально)

Домены на одном CDN часто имеют общий IP-адрес, и маршрут, заданный для одного из них, задевает остальные. С Fake IP клиент получает вместо настоящего адреса подменный, свой для каждого домена (например, `google.com` → `198.19.0.0`, `youtube.com` → `198.19.0.1`), а роутер через NAT направляет его на настоящий адрес с учётом выбранного интерфейса.

По умолчанию функция выключена. Настраивается в `config.yaml`, изменения применяются после перезапуска сервиса:
```yaml
app:
  dnsProxy:
    fakeIP:
      enabled: true
      mode: routed
      maxAddresses: 0
      pool:
        - 198.19.0.0/16
        - 2001:2::/112
```

- `mode` – каким доменам подменять адреса:
  - `all` – всем. Правило, добавленное позже, сразу действует и на уже полученные клиентами адреса;
  - `routed` – только тем, которые сейчас подпадают под правила. Домен, добавленный в правила позже, маршрутизируется по настоящему адресу (вместе с соседями по нему), пока клиент не запросит его заново;
- `maxAddresses` – сколько подменных адресов оставлять в ответе (отдельно для IPv4 и IPv6), остальные отбрасываются: `1` – только первый, `0` – все. Уменьшает число записей NAT; сочетается с любым `mode`;
- `pool` – подсети для подменных адресов. Не должны пересекаться с сетями, которые используются у вас. Частные сети (`10.0.0.0/8`, `fc00::/7` и т. п.) лучше не указывать: браузеры могут блокировать обращения сайтов к ним или спрашивать разрешение на доступ к локальной сети.

Особенности:
- адреса локальной сети и самого роутера подменяются, только если домен подпадает под правила;
- после остановки или перезапуска сервиса полученные ранее подменные адреса перестают работать, пока клиент не запросит домен заново (TTL ограничен одной минутой);
- в режиме перехвата `nfqueue` ответы DNS по TCP изменить нельзя, в них остаются настоящие адреса.

## Сборка веб-интерфейса

`src/frontend` — сабмодуль [MagiTrickle/webui](https://github.com/MagiTrickle/webui).
Команда `make build_frontend` инициализирует его и собирает вариант `magitrickle` в `.build/frontend`. Нужны Git и Bun.
После смены ветки выполните `git submodule update --init -- src/frontend`.

## Поддержка

* [Официальный сайт](https://magitrickle.dev)
* [Форум на Keenetic Community](https://forum.keenetic.ru/topic/20125-magitrickle)
* [Канал Telegram](https://t.me/MagiTrickle)
* [Чат Telegram](https://t.me/MagiTrickleChat)
* [Финансовая поддержка](https://boosty.to/magitrickle)