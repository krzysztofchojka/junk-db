# junk-db: awarie i odzyskiwanie

## Zanim coś padnie

**Pobierz tę instrukcję** przyciskiem wyżej i trzymaj ją poza serwerami: gdy padną wszystkie, panel też nie zadziała.

### Co zapisać

Trzymaj to w menedżerze haseł, a nie na serwerach junk-db:

| Co | Skąd wziąć | Po co |
|---|---|---|
| **Klucz ratunkowy** (`jdbkey1.…`) | Backupy → Klucz ratunkowy albo `jdb rescue` | bez niego nikt nie odczyta backupów |
| Adres, klucz i sekret miejsca na backupy | miejsce, w którym je tworzyłeś; junk-db ich nie pokaże | bez nich nowy serwer nie dosięgnie backupów |
| Dostęp SSH do serwerów i panelu DNS | dostawcy serwerów i domeny | postawienie serwera pod starym adresem |

Klucz ratunkowy jest jeden dla całej sieci i się nie zmienia. Zapisujesz go raz, nowe bazy i serwery niczego tu nie zmieniają. Kto ma klucz i dostęp do backupów, przeczyta wszystkie bazy.

Jeśli backupy leżą w **junk-cloud**, zapisz też jego zestaw ratunkowy i hasło zestawu. Gdy junk-cloud stoi na tych samych serwerach co junk-db, po utracie wszystkich najpierw odtwarzasz junk-cloud, a dopiero potem junk-db.

### Co sprawdzać raz na jakiś czas

- Każda baza ma pełną kopię, a zakładka Backupy pokazuje backup z ostatniej doby.
- Backup da się odtworzyć: Backupy → Odtwórz, nowa nazwa, a po obejrzeniu danych usuń tę bazę.
- Zapisany klucz ratunkowy zgadza się z tym z panelu.

### Polecenia

Część kroków robi się na serwerze. Skróty używane niżej:

```sh
alias jdb='sudo -u junkdb junk-db /var/lib/junk-db'
get=https://github.com/krzysztofchojka/junk-db/releases/latest/download/get.sh
```

## Co się stało?

| Sytuacja | Co robi sieć | Co robisz Ty |
|---|---|---|
| Serwer padł, ale wróci | bazy przechodzą na inny serwer, a po powrocie kopia sama się uzupełnia | nic |
| Baza zawisła, ale serwer działa | po ok. 12 s zatrzymuje ją i przechodzi na pełną kopię, a dawny główny sam się uzupełnia | sprawdź `journalctl -u junk-db`: częste zawieszenia to zwykle chory dysk albo brak pamięci |
| Jeden serwer przepadł na zawsze | działa dalej | [wymień serwer](#wymiana-jednego-serwera) |
| Przepadła większość, został co najmniej jeden serwer z danymi | zapisy stoją | [zostaw sieć na ostatnim](#został-tylko-jeden-serwer) |
| Baza straciła jednocześnie główny i pełną kopię | ta baza stoi, inne działają | [odtwórz bazę](#odtworzenie-jednej-bazy) |
| Przepadły wszystkie serwery albo został sam świadek | nic nie działa | [nowa sieć z klucza](#przepadła-cała-sieć) |
| Ktoś skasował dane | kasowanie jest już na wszystkich kopiach | [odtwórz backup obok](#skasowane-dane) |

**Najpierw sprawdź, czy serwer na pewno nie wróci.** Restart u dostawcy, naprawa sieci albo nginx są prostsze od odbudowy i niczego nie tracą:

```sh
systemctl status junk-db
journalctl -u junk-db -n 50 --no-pager
jdb status
```

## Wymiana jednego serwera

Reszta sieci działa, więc bez pośpiechu. Pamiętaj tylko, że sieć trzech serwerów bez jednego nie przeżyje następnej awarii.

1. **Skreśl stary:** Serwery → Usuń przy serwerze, który nie odpowiada, albo `jdb remove NAZWA`. Dopóki serwer działa, sieć odmówi.
2. **Dodaj nowy:** Serwery → Dodaj serwer. Uruchom na nim polecenie z panelu. Może mieć nazwę i domenę starego.
3. **Wskaż mu bazy:** Bazy → Serwery przy każdej bazie, która straciła kopię. Nowy serwer pobierze całość sam.
4. Poczekaj, aż każda baza znów pokaże, że zapis jest w dwóch miejscach.

Gdy sieć odmówi skreślenia, bo baza była główna na straconym serwerze i nie miała pełnej kopii, najpierw [odtwórz tę bazę](#odtworzenie-jednej-bazy).

**Skreślony serwer jednak wrócił?** Sieć go nie wpuści. Żeby dołączyć go znowu, odłóż na bok jego stare dane i użyj nowego polecenia z panelu:

```sh
sudo systemctl stop junk-db
sudo mv /var/lib/junk-db /var/lib/junk-db.stare
```

## Został tylko jeden serwer

Gdy przepadła większość, ocalały serwer sam nie przyjmie zapisów: nie wie, czy pozostałe nie działają gdzieś bez niego. Ty to wiesz, więc możesz mu na to pozwolić.

**Zrób to tylko, gdy pozostałe serwery przepadły na zawsze albo są wyłączone.** Inaczej powstaną dwie różne wersje baz, których nie da się połączyć.

Na ocalałym serwerze z danymi (jeśli zostało ich kilka, na tym, który ma pełne kopie baz):

```sh
sudo systemctl stop junk-db
jdb alone                       # poprosi o nazwę tego serwera
sudo systemctl start junk-db
jdb status
```

Polecenie wypisze, które bazy mają tu komplet danych. Ruszą od razu, z tymi samymi adresami, hasłami i kontami panelu. Pozostałe [odtwórz z backupu](#odtworzenie-jednej-bazy).

Potem dodaj dwa nowe serwery: Serwery → Dodaj serwer i Bazy → Serwery. Do tego czasu nic nie chroni przed następną awarią. Inne ocalałe serwery dołącz jako nowe, po odłożeniu ich starych danych, jak przy [wymianie](#wymiana-jednego-serwera).

## Odtworzenie jednej bazy

Wracasz do chwili ostatniego backupu. Zapisy późniejsze przepadły.

```sh
jdb backups                                               # wybierz backup
jdb status                                                # zapamiętaj porty bazy
jdb delete sklep                                          # usuwa zepsutą bazę z sieci
jdb restore -port 15432 sklep/20260101-030000.jdb sklep wawa,dom
```

Z tym samym portem aplikacje na serwerach junk-db połączą się bez żadnych zmian: nazwa bazy, użytkownik i hasło pochodzą z backupu. Usunięcie bazy kasuje jednak jej **klucze dostępu** i **publiczne porty**, więc aplikacjom spoza sieci utwórz nowe.

Usunięte dane leżą jeszcze tydzień w `/var/lib/junk-db/kosz` na serwerach, które działają.

## Skasowane dane

Nie usuwaj obecnej bazy. Odtwórz backup obok niej i przenieś, czego brakuje:

1. Backupy → Odtwórz przy backupie sprzed pomyłki i podaj nową nazwę, na przykład `sklep_wczoraj`.
2. Połącz się z obiema bazami i skopiuj brakujące wiersze.
3. Usuń bazę pomocniczą.

## Przepadła cała sieć

Potrzebujesz klucza ratunkowego oraz adresu, klucza i sekretu miejsca na backupy. Wrócą bazy z ostatnich backupów. **Nie wrócą:** konta panelu, klucze dostępu aplikacji, publiczne porty i lista serwerów.

Jeśli backupy były w junk-cloud, który też przepadł, zacznij od jego odtworzenia.

**1. Pierwszy serwer**, czysty Ubuntu lub Debian. Najlepiej ustaw jego domenę na adres, pod którym był stary:

```sh
read -rs JDB_RESCUE && export JDB_RESCUE                  # wklej klucz ratunkowy i naciśnij Enter
curl -fsSL $get | sudo --preserve-env=JDB_RESCUE sh -s init -name wawa -listen 127.0.0.1:7781 -addr https://s1.db.example.com
unset JDB_RESCUE
```

Skieruj domenę przez proxy na `http://127.0.0.1:7781` z włączonymi WebSockets.

**2. Konto i backupy:**

```sh
jdb user ania                                             # nowe hasło do panelu
jdb backup-to -keep 14 https://cloud.example.com/kopie    # zapyta o klucz i sekret
jdb backups
```

Gdy lista jest pusta, sprawdź adres i nazwę bucketu.

**3. Bazy**, każdą pod starą nazwą i na starym porcie (domyślne: 15432 PostgreSQL, 13306 MariaDB, 17017 MongoDB, każda następna o 2 wyżej):

```sh
jdb restore -port 15432 sklep/20260101-030000.jdb sklep wawa
jdb url sklep
```

**4. Reszta serwerów:** Serwery → Dodaj serwer, najlepiej do trzech, a potem Bazy → Serwery, żeby każda baza znów miała pełną kopię.

**5. Dostęp z zewnątrz:** utwórz aplikacjom nowe klucze i ponownie wystaw publiczne porty. Certyfikat `junk-db-ca.pem` zostaje ten sam.

**6. Panel na Cloudflare**, jeśli go używasz: `jdb site https://db.example.com`, a gdy zmieniły się adresy serwerów, wdróż stronę ponownie.

## Dostęp do panelu

- **Zapomniane hasło albo zgubiony passkey:** na dowolnym serwerze z danymi `jdb user ania` wypisze nowe hasło i znów pozwoli się nim logować.
- **Panel na Cloudflare nie działa:** ten sam panel jest pod adresem każdego serwera z danymi, na przykład `https://s1.db.example.com`.
- **Ktoś poznał klucz ratunkowy:** nie da się go zmienić w działającej sieci. Zmień od razu dostęp do backupów, a potem załóż nową sieć bez starego klucza i przenieś do niej dane.
