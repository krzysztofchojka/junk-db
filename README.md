# junk-db

**Bazy danych, które przeżywają awarię serwera.** Aplikacja łączy się z `127.0.0.1`, a junk-db pilnuje kopii na innych serwerach i sam przełącza na nie, gdy główny padnie. Rodzeństwo [junk-cloud](https://github.com/krzysztofchojka/junk-cloud).

> Wersja 0.1, wczesna. Działają PostgreSQL 18, MariaDB 11.8 i szyfrowane kopie zapasowe. Panel, aktualizacje z panelu i Cassandra są w planie. **Nie trzymaj tu jeszcze jedynej kopii danych.**

## Jak to działa

- Każda baza ma jeden serwer **główny** i kopie na żywo. Zapis jest potwierdzany, gdy ma go też pełna kopia. Gdy żadna kopia nie działa, główny pracuje sam, a sieć to zapamiętuje.
- Serwery **głosują**. Do automatycznego przełączania trzeba trzech; trzeci może być świadkiem bez danych i bez haseł, także za NAT-em.
- Główny odcięty od większości przestaje przyjmować zapisy, więc nie powstaną dwie wersje bazy.
- Serwery łączą się tunelem HTTP z wzajemnym TLS 1.3 i przypiętymi kluczami. Przechodzi przez nginx na 443 i działa na dowolnym porcie. Serwery bez wspólnego połączenia rozmawiają przez trzeci, który widzi tylko szyfrogram.
- Silniki leżą w `/opt/junk-db` i słuchają tylko na prywatnych gniazdach. Baz z systemu junk-db nie rusza.

## Panel

Każdy serwer z danymi podaje panel pod własnym adresem. Konto zakładasz na dowolnym z nich:

```
jdb user ania          # wypisze hasło; to samo polecenie nadaje nowe, gdy je zgubisz
```

Panel otwieraj przez `https://`. Bez szyfrowania logowanie działa tylko z sieci prywatnej. W zakładce Konto dodasz passkey i możesz wyłączyć logowanie samym hasłem. Każde konto ma pełny dostęp.

Wspólny adres, który przeżyje awarię serwerów, daje statyczna strona na Cloudflare. Przeglądarka łączy się z niej wprost z najszybszym działającym serwerem, dlatego adresy serwerów muszą być poddomenami adresu strony (np. `s1.db.example.com` dla `db.example.com`):

```
jdb site https://db.example.com
CLOUDFLARE_API_TOKEN=… deploy/cloudflare/deploy.sh https://s1.db.example.com
```

Usunięta baza i odjęte kopie leżą jeszcze tydzień w `/var/lib/junk-db/kosz`.

## Instalacja (Ubuntu, Debian; amd64, arm64)

Pierwszy serwer:

```sh
get=https://github.com/krzysztofchojka/junk-db/releases/latest/download/get.sh
curl -fsSL $get | sudo sh -s init -name wawa -listen 0.0.0.0:7781 -addr http://1.2.3.4:7781
sudo -u junkdb junk-db /var/lib/junk-db user ania          # konto panelu
```

Następne dodasz w panelu: Serwery → Dodaj serwer poda gotowe polecenie. Nową wersję instaluje `curl -fsSL $get | sudo sh -s update`, serwer po serwerze. Skrypt sprawdza podpis wydania. Ze źródeł: `make release`, potem `sudo dist/install.sh …` (potrzebne Go).

Bez `-addr` serwer jest traktowany jak za NAT-em i sam łączy się z pozostałymi. Dla świadka dodaj `JDB_WITNESS=1` przed `sh`.

```sh
alias jdb='sudo -u junkdb junk-db /var/lib/junk-db'
jdb create sklep wawa,dom         # porty 15432 (zapis) i 15433 (odczyt z najbliższej kopii)
jdb create -engine mariadb -port 13306 blog wawa,dom
jdb url sklep                     # gotowe adresy z hasłem
jdb status
jdb switch sklep dom              # planowane przełączenie
```

Port odczytu może być chwilę spóźniony. Aplikacja musi umieć ponowić zerwane połączenie. Gdy połączenie zerwie się w trakcie zapisu, zapis mógł się udać, mimo że aplikacja nie dostała potwierdzenia.

## Kopie zapasowe

```sh
jdb backup-to -keep 14 https://cloud.example.com/kopie # adres/bucket; pyta o klucz i sekret
jdb rescue                                            # klucz ratunkowy: zapisz go poza serwerami
jdb backup sklep                                      # teraz; poza tym raz na dobę samo
jdb backups
jdb restore -port 15442 sklep/20260101-030000.jdb sklep_kopia wawa,dom
```

Adresem może być dowolne S3 albo **panel junk-cloud**. Wtedy junk-db sam pobiera listę serwerów i do każdej kopii wybiera najszybszy działający, więc awaria jednego nie zatrzymuje backupów. Jeśli bucket leży tylko na tym samym komputerze co baza, taka kopia nie chroni przed jego utratą: ustaw w junk-cloud kopie na innych dyskach.

Kopia jest szyfrowana (AES-256-GCM), zanim opuści serwer. Odtwarzanie zawsze tworzy nową bazę i nigdy nie nadpisuje istniejącej. Nazwa bazy i użytkownika w środku zostają stare, a adres poda `jdb url`. Na razie wracasz do chwili zrobienia kopii, nie do dowolnej minuty.

## Znane ograniczenia

- MariaDB: były główny po awarii pobiera całą bazę od nowa, co przy dużych bazach potrwa. Połączenia aplikacji nie mają roota.
- Nie da się jeszcze założyć nowej sieci z samego klucza ratunkowego.

- Między ARM a x86 PostgreSQL nie gwarantuje replikacji. W naszej próbie zgadzało się wszystko poza partycjami haszowanymi po wewnętrznym typie `"char"` ([błąd #19587](https://www.postgresql.org/message-id/19587-4416a590531c9c73@postgresql.org)): **nie używaj ich**. Zwykłe `char(n)`, `varchar` i `text` to inne typy.
- Nie ma jeszcze usuwania serwerów ani baz z sieci.

## Testy

`sudo dist/install.sh engine`, a potem `test/many.sh mariadb:Power postgres:Quorum` (scenariusze: Power, Freeze, Quorum; potrzebny `chaos.test` obok) uruchamia sieci po trzy serwery, wyrywa im wtyczki i sprawdza, czy nie zginął żaden potwierdzony zapis.
