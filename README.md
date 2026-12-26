<p align="center">
  <img src="https://raw.githubusercontent.com/MagiTrickle/MagiTrickle/develop/img/logo256.png" alt="MagiTrickle logo"/>
</p>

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

### Entware и OpenWrt до 24.10 включительно (opkg)

```shell
opkg update && opkg install magitrickle
```

### OpenWrt 25.12 и новее (apk)

```shell
apk update && apk add --upgrade magitrickle
```

По умолчанию сервис стартует после установки и перезапускается при обновлении.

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

## Журнал DNS-запросов

При запуске сервиса запись выключена. Откройте **Настройки → DNS-запросы**, нажмите **Начать запись** и подтвердите действие. Само открытие вкладки не запускает запись.

История общая для всех пользователей. Роутер продолжает записывать запросы после закрытия вкладки. **Очистить журнал** удаляет историю и оставляет запись включённой. **Остановить запись** удаляет историю и освобождает память. После перезапуска сервиса история пуста, запись нужно включить заново.

В `app.dnsJournal.size` задаётся максимальное число записей в памяти. По умолчанию это 1000. Значение `0` запрещает включать запись.

## Fake IP (экспериментально)

Fake IP позволяет задать разные маршруты для сайтов с общим IP-адресом. Чтобы включить режим, укажите `enabled: true` в разделе `app.dnsProxy.fakeIP` файла [`config.yaml`](files/common/var/lib/magitrickle/config.yaml#L27-L33) и перезапустите MagiTrickle.

## Поддержка

* [Официальный сайт](https://magitrickle.dev)
* [Форум на Keenetic Community](https://forum.keenetic.ru/topic/20125-magitrickle)
* [Канал Telegram](https://t.me/MagiTrickle)
* [Чат Telegram](https://t.me/MagiTrickleChat)
