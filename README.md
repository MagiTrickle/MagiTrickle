<p align="center">
  <img src="https://raw.githubusercontent.com/MagiTrickle/MagiTrickle/develop/img/logo256.png" alt="MagiTrickle logo"/>
</p>

MagiTrickle
=======

## Назначение

MagiTrickle (произносится *Мэджитрикл*) позволяет настроить на роутере маршруты для отдельных доменов и IP-подсетей. Например, можно открывать одни сайты через VPN, а другие — напрямую.

<p align="center">
  <img src="https://raw.githubusercontent.com/MagiTrickle/MagiTrickle/develop/img/main_screenshot.png" alt="MagiTrickle Screenshot"/>
</p>

После запуска сервиса роутер узнаёт IP-адрес домена из первого ответа DNS и применяет правило. Если устройство уже сохранило адрес в кэше, дождитесь нового DNS-запроса через роутер или очистите DNS-кэш на устройстве.

## Установка и обновление

Перед первой установкой добавьте репозиторий MagiTrickle.

```shell
wget -qO- http://bin.magitrickle.dev/packages/add_repo.sh | sh
```

### Entware

**Установка**

```shell
opkg update && opkg install magitrickle
/opt/etc/init.d/S99magitrickle start
```

**Обновление**

```shell
opkg update && opkg install magitrickle
/opt/etc/init.d/S99magitrickle restart
```

### OpenWrt 25.12 и новее (apk)

**Установка**

```shell
apk update && apk add magitrickle
service magitrickle start
```

**Обновление**

```shell
apk update && apk add magitrickle
service magitrickle restart
```

### OpenWrt 24.10 и более ранние версии (opkg)

**Установка**

```shell
opkg update && opkg install magitrickle
service magitrickle start
```

**Обновление**

```shell
opkg update && opkg install magitrickle
service magitrickle restart
```

## Типы правил

| Тип | Пример паттерна | К чему применяется правило |
| --- | --- | --- |
| `Domain` | `example.org` | Только `example.org` |
| `Namespace` | `example.org` | `example.org` и все его поддомены |
| `Wildcard` | `*.example.org` | Только поддомены `example.org` любого уровня |
| `Regex` | `^cdn[0-9]\.example\.org$` | От `cdn0.example.org` до `cdn9.example.org` |
| `IPv4 subnet` | `192.0.2.0/24` | От `192.0.2.0` до `192.0.2.255` |
| `IPv6 subnet` | `2001:db8::/126` | От `2001:db8::` до `2001:db8::3` |

В шаблонах `Wildcard` звёздочка `*` заменяет любое число символов, а `?` — ровно один.

## Fake IP (экспериментально)

Fake IP позволяет задать разные маршруты для сайтов с общим IP-адресом. Чтобы включить режим, укажите `enabled: true` в разделе `app.dnsProxy.fakeIP` файла [`config.yaml`](files/common/var/lib/magitrickle/config.yaml#L27-L33) и перезапустите MagiTrickle.

## Поддержка

* [Официальный сайт](https://magitrickle.dev)
* [Форум на Keenetic Community](https://forum.keenetic.ru/topic/20125-magitrickle)
* [Канал Telegram](https://t.me/MagiTrickle)
* [Чат Telegram](https://t.me/MagiTrickleChat)
