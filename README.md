# junk-db

**Bazy danych, które przeżywają awarię serwera.** Aplikacja łączy się z `127.0.0.1`, a junk-db pilnuje kopii na innych serwerach i sam przełącza na nie, gdy główny padnie. Rodzeństwo [junk-cloud](https://github.com/krzysztofchojka/junk-cloud).

> Wersja 0.1, wczesna. Działa PostgreSQL 18. MariaDB, baza dokumentowa, panel, backupy i aktualizacje z panelu są w planie. **Nie trzymaj tu jeszcze jedynej kopii danych.**

## Jak to działa

- Każda baza ma jeden serwer **główny** i kopie na żywo. Zapis jest potwierdzany, gdy ma go też pełna kopia. Gdy żadna kopia nie działa, główny pracuje sam, a sieć to zapamiętuje.
- Serwery **głosują**. Do automatycznego przełączania trzeba trzech; trzeci może być świadkiem bez danych i bez haseł, także za NAT-em.
- Główny odcięty od większości przestaje przyjmować zapisy, więc nie powstaną dwie wersje bazy.
- Serwery łączą się tunelem HTTP z wzajemnym TLS 1.3 i przypiętymi kluczami. Przechodzi przez nginx na 443 i działa na dowolnym porcie. Serwery bez wspólnego połączenia rozmawiają przez trzeci, który widzi tylko szyfrogram.
- PostgreSQL leży w `/opt/junk-db` i słucha tylko na prywatnym gnieździe. Baz z systemu junk-db nie rusza.

## Instalacja (Ubuntu, Debian; amd64, arm64)

```sh
make release                      # potrzebne Go; wynik w dist/
sudo dist/install.sh init -name wawa -listen 0.0.0.0:7781 -addr http://1.2.3.4:7781
sudo -u junkdb junk-db /var/lib/junk-db invite data        # albo witness
sudo dist/install.sh join -name dom -listen 127.0.0.1:7781 ZAPROSZENIE
```

Bez `-addr` serwer jest traktowany jak za NAT-em i sam łączy się z pozostałymi. Dla świadka dodaj `JDB_WITNESS=1` przed `dist/install.sh`.

```sh
alias jdb='sudo -u junkdb junk-db /var/lib/junk-db'
jdb create sklep wawa,dom         # porty 15432 (zapis) i 15433 (odczyt z najbliższej kopii)
jdb url sklep                     # gotowe adresy z hasłem
jdb status
jdb switch sklep dom              # planowane przełączenie
```

Port odczytu może być chwilę spóźniony. Aplikacja musi umieć ponowić zerwane połączenie. Gdy połączenie zerwie się w trakcie zapisu, zapis mógł się udać, mimo że aplikacja nie dostała potwierdzenia.

## Znane ograniczenia

- Między ARM a x86 PostgreSQL nie gwarantuje replikacji. W naszej próbie zgadzało się wszystko poza partycjami haszowanymi po wewnętrznym typie `"char"` ([błąd #19587](https://www.postgresql.org/message-id/19587-4416a590531c9c73@postgresql.org)): **nie używaj ich**. Zwykłe `char(n)`, `varchar` i `text` to inne typy.
- Nie ma jeszcze usuwania serwerów ani baz z sieci.

## Testy

`JDB_PG_BIN=/opt/junk-db/pg18/usr/lib/postgresql/18/bin make test` uruchamia trzy sieci po trzy serwery, wyrywa im wtyczki i sprawdza, czy nie zginął żaden potwierdzony zapis.
