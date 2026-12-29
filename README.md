# junk-db

**Bazy danych, które przeżywają awarię serwera.** Aplikacja łączy się z `127.0.0.1`, a junk-db pilnuje kopii na innych serwerach i sam przełącza na nie, gdy główny padnie. Rodzeństwo [junk-cloud](https://github.com/krzysztofchojka/junk-cloud).

> Wersja 0.5, wczesna. Działają PostgreSQL 18, MariaDB 11.8 i MongoDB 8.0. **Nie trzymaj tu jeszcze jedynej kopii danych.**

**Łączysz aplikację?** Zacznij od [dokumentacji z przykładami dla Node.js i PHP](internal/node/web/docs/docs.md). To samo pokazuje zakładka Dokumentacja w panelu, także bez logowania.

## Jak to działa

- Każda baza ma jeden serwer **główny** i kopie na żywo. Zapis jest potwierdzany, gdy ma go też pełna kopia. Gdy żadna kopia nie działa, główny pracuje sam, a sieć to zapamiętuje.
- Serwery **głosują**. Do automatycznego przełączania trzeba trzech; trzeci może być świadkiem bez danych i bez haseł, także za NAT-em.
- Silnik, który **zawisł**, ale nie padł, junk-db zabija po ok. 12 s ciszy i oddaje bazę pełnej kopii. Gdy nie ma kto przejąć, uruchamia go od nowa po ok. 40 s.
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

## Aktualizacje

Panel → Serwery → Aktualizuj wszystkie, albo `jdb update`. Serwery aktualizują się po kolei, a bazy przechodzą w tym czasie na inne. Każdy serwer sam sprawdza podpis wydania i odrzuca starsze wersje. Gdy nowa nie wstanie w 4 minuty, wraca do poprzedniej, a reszta sieci zostaje nietknięta.

Serwery w wersji 0.2 i starsze zaktualizuj raz ręcznie: `curl -fsSL $get | sudo sh -s update`. Dopiero to polecenie instaluje usługę aktualizacji.

Aktualizacja podmienia tylko program. MongoDB (od wersji 0.5) doinstaluj raz na serwerach, które mają ją trzymać: `curl -fsSL $get | sudo sh -s engine`. Świadek jej nie potrzebuje.

## Dostęp spoza sieci (443)

Aplikacja na obcym serwerze łączy się przez `https://` z dowolnym serwerem junk-db. Nie trzeba otwierać portów baz ani dodawać maszyny do sieci. Klucz do jednej bazy tworzysz w panelu: Bazy → Dostęp z zewnątrz (albo `jdb access sklep nazwa`). Usunięcie klucza zrywa też trwające połączenia. Wystarczy, że serwer z danymi ma adres `https://`, a proxy przepuszcza WebSockets.

**Linux z systemd** (powstaje usługa, aplikacja łączy się z `127.0.0.1` jak zwykle):

```sh
curl -fsSL https://github.com/krzysztofchojka/junk-db/releases/latest/download/connect.sh | sudo JDB_KEY=jdbc1.… sh -s sklep
```

**Mac, Windows, kontener:** `junk-db-connect` z [wydań](https://github.com/krzysztofchojka/junk-db/releases/latest), z kluczem w `JDB_KEY` albo `-file PLIK`. Port zmienia `-port`.

**Bez własnych programów:** [junkdb.php](internal/node/web/docs/junkdb.php) albo [junkdb.mjs](internal/node/web/docs/junkdb.mjs) (Node.js, serverless) pyta bazę przez HTTPS i sam przechodzi na inny serwer. Nie zastępuje PDO ani zwykłych sterowników, więc WordPress tak nie zadziała.

**Dowolny język:**

```sh
curl https://s1.db.example.com/-/v1/sql -H "Authorization: Bearer ID.SEKRET" \
  -d '{"queries":[{"sql":"select * from posts where id = $1","params":[5]}]}'
```

`ID` i `SEKRET` to pola `i` i `s` klucza (po `jdbc1.` jest JSON w base64url). Odpowiedź: `{"results":[{"columns":[…],"rows":[[…]],"affected":1,"insert_id":0}]}`. Kilka zapytań to jedna transakcja. Dane binarne idą jako `{"base64":"…"}`. Limity: 25 s, 10 000 wierszy, 8 MB. Nie używaj klucza w kodzie strony wykonywanym w przeglądarce: daje pełny dostęp do bazy.

### Publiczny port (WordPress, zwykłe PDO)

Gdy na hostingu nie uruchomisz programu, wystaw bazę na serwerze z publicznym IP albo przekierowanym portem: Bazy → Dostęp z zewnątrz → Wystaw na serwerze, albo:

```sh
jdb public sklep wawa 24432 s1.db.example.com:24432 203.0.113.7,198.51.100.0/24
jdb ca > junk-db-ca.pem                    # certyfikat dla aplikacji, ten sam dla wszystkich serwerów
```

Port wymaga TLS 1.2 lub nowszego, wpuszcza tylko z podanych adresów i tylko użytkownika aplikacji. Otwórz go też w zaporze. Panel poda gotowe ustawienia dla PDO i WordPressa. Wystaw bazę na dwóch serwerach: sterowniki PostgreSQL same przejdą na drugi, a w MySQL aplikacja musi spróbować drugiego adresu. Port działa też na serwerze, który nie jest główny.

## Wiele regionów

Aplikacja w każdym regionie łączy się ze swoim `127.0.0.1` (serwer w sieci) albo z najszybszym serwerem (`junk-db-connect`). Port odczytu odpowiada z lokalnej kopii, więc szybko. Zapis zawsze idzie do jednego serwera głównego, a w trybie bezpiecznym czeka jeszcze na drugą kopię. Dlatego główny i pełną kopię trzymaj blisko siebie i blisko miejsca, gdzie zapisów jest najwięcej, a dalsze regiony niech mają kopie do odczytu.

Gdy kopii jest więcej, zapisy potwierdza najbliższa z nich: serwer główny sam mierzy odległość i po minucie wyraźnej różnicy przechodzi na bliższą. Po awarii bliskiej kopii zapisy potwierdza dalsza, więc są bezpieczne, ale wolniejsze, a gdy bliska wróci i nadrobi zaległości, przejmuje potwierdzanie z powrotem.

**Kopia zapasowa.** Serwer słaby albo daleki może trzymać kopię, która nie potwierdza zapisów i nigdy sama nie przejmie bazy: panel → Bazy → Serwery → „tylko zapasowa” albo `jdb spare sklep hel1` (`jdb spare sklep -` to cofa). Kopia nadal nadąża i obsługuje odczyt, a serwer głosuje. Pamiętaj, że gdy zostaną same kopie zapasowe, baza po awarii głównego czeka na jego powrót.

## Kosz

Usunięta baza i odjęte kopie leżą jeszcze tydzień w `/var/lib/junk-db/kosz`.

## Instalacja (Ubuntu, Debian; amd64, arm64)

Pierwszy serwer:

```sh
get=https://github.com/krzysztofchojka/junk-db/releases/latest/download/get.sh
curl -fsSL $get | sudo sh -s init -name wawa -listen 0.0.0.0:7781 -addr http://1.2.3.4:7781
sudo -u junkdb junk-db /var/lib/junk-db user ania          # konto panelu
```

Następne dodasz w panelu: Serwery → Dodaj serwer poda gotowe polecenie. Skrypt sprawdza podpis wydania. Ze źródeł: `make release`, potem `sudo dist/install.sh …` (potrzebne Go).

Bez `-addr` serwer jest traktowany jak za NAT-em i sam łączy się z pozostałymi. Dla świadka dodaj `JDB_WITNESS=1` przed `sh`.

Świadek może też działać w kontenerze bez systemd (ok. 25 MB pamięci, trwały dysk w `/data`), np. na Fly.io: polecenia są w `deploy/fly/fly.toml`. Aktualizuje się z panelu jak pozostałe.

```sh
alias jdb='sudo -u junkdb junk-db /var/lib/junk-db'
jdb create sklep wawa,dom         # porty 15432 (zapis) i 15433 (odczyt z najbliższej kopii)
jdb create -engine mariadb -port 13306 blog wawa,dom
jdb create -engine mongodb czat wawa,dom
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

## Gdy padną serwery

Wymiana jednego serwera, praca na ostatnim ocalałym i odbudowa całej sieci z klucza ratunkowego: [awarie i odzyskiwanie](internal/node/admin.md). To samo jest w panelu, w zakładce Dokumentacja po zalogowaniu.

## Znane ograniczenia

- **MongoDB** ma kilka własnych zasad:
  - Zostaw w adresie `directConnection=true` i `w=majority`. Bez pierwszego sterownik się nie połączy, a z `w=1` awaria może zabrać ostatnie zapisy.
  - Wymaga Ubuntu 22.04 lub 24.04 albo Debiana 12 lub 13 (Debian tylko x86) i procesora z AVX, a na ARM v8.2. Gdzie indziej instalator ją pominie. `JDB_MONGO=0` pomija ją zawsze.
  - Ma licencję SSPL: wolno jej używać w swoich i cudzych aplikacjach, ale nie sprzedawać jej samej jako usługi. Instalator pobiera ją prosto od producenta.
  - Kopia bez danych pobiera całość, a powrót byłego głównego zwykle wymaga tylko wyrównania. MongoDB potrafi się przy tym zawiesić; junk-db uruchamia ją wtedy ponownie.
  - API SQL i `junkdb.php` jej nie obsługują.
- MariaDB: były główny po awarii pobiera całą bazę od nowa, co przy dużych bazach potrwa. Połączenia aplikacji nie mają roota.
- Klucza ratunkowego nie da się zmienić w działającej sieci.

- Między ARM a x86 PostgreSQL nie gwarantuje replikacji. W naszej próbie zgadzało się wszystko poza partycjami haszowanymi po wewnętrznym typie `"char"` ([błąd #19587](https://www.postgresql.org/message-id/19587-4416a590531c9c73@postgresql.org)): **nie używaj ich**. Zwykłe `char(n)`, `varchar` i `text` to inne typy.

## Testy

`sudo dist/install.sh engine`, a potem `test/many.sh mariadb:Power postgres:Quorum mongodb:Freeze` (scenariusze: Power, Freeze, Hang, Quorum, Rescue; potrzebny `chaos.test` obok) uruchamia sieci po trzy serwery, wyrywa im wtyczki i sprawdza, czy nie zginął żaden potwierdzony zapis. `test/near.sh` sprawdza, czy zapisy potwierdza najbliższa kopia, `test/access.sh` sprawdza dostęp z zewnątrz, a `test/update.sh` aktualizacje (instaluje junk-db, więc tylko na jednorazowej maszynie).
