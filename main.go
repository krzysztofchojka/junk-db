// junk-db: bazy danych, które przeżywają awarię serwera.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"junkdb/internal/backup"
	"junkdb/internal/mesh"
	"junkdb/internal/node"
	"junkdb/internal/update"
)

var version = "dev"

const usage = `junk-db KATALOG POLECENIE

  init   -name N -listen A:P [-addr URL] [-pg-bin K]    nowa sieć; z JDB_RESCUE w środowisku używa
                                                        starego klucza ratunkowego i odczyta stare kopie
  join   -name N -listen A:P [-addr URL] [-pg-bin K] ZAPROSZENIE
  run                                                   praca (usługa)
  remove SERWER                                         skreśla serwer, który nie wróci
  alone                                                 większość serwerów przepadła: zostaje tylko ten
                                                        (przy zatrzymanej usłudze)
  invite data|witness                                   zaproszenie, ważne godzinę
  status
  create [-engine mariadb|mongodb] [-port P] [-fast] BAZA SERWER[,SERWER…]        pierwszy będzie główny
  url    BAZA                                           adresy: główny i odczyt
  access BAZA NAZWA                                     klucz dla aplikacji spoza sieci (przez 443)
  access-off BAZA NAZWA                                 usuwa klucz i zrywa jego połączenia
  public BAZA SERWER PORT ADRES[:PORT] SKĄD[,SKĄD…]     wystawia bazę w internecie z wymuszonym TLS;
                                                        SKĄD to adresy IP lub sieci, 0.0.0.0/0 = wszyscy
  public-off BAZA SERWER
  ca                                                    certyfikat do sprawdzania publicznych portów
  switch BAZA SERWER                                    planowane przełączenie
  members BAZA SERWER[,SERWER…]                         które serwery trzymają kopię
  spare BAZA SERWER[,SERWER…]|-                         kopie zapasowe: nadążają, ale nie potwierdzają
                                                        zapisów i nie przejmują bazy; - = żadna
  delete BAZA                                           usuwa bazę; dane leżą jeszcze tydzień w koszu

  update                                                nowa wersja na wszystkich serwerach, po kolei

  user   NAZWA                                          konto panelu: nowe albo nowe hasło
  user-delete NAZWA
  site   https://DOMENA                                 wspólny adres panelu

  backup-to [-keep N] ADRES                             miejsce na kopie: panel junk-cloud lub S3
                                                        (https://adres/bucket) albo dir:/folder; klucz i sekret S3 ze stdin
  backup BAZA                                           kopia teraz (co dobę robi się sama)
  backups                                               lista kopii
  restore [-port P] KOPIA NOWA_NAZWA SERWER[,SERWER…]   odtwarza jako nową bazę
  rescue                                                klucz ratunkowy: bez niego kopie są bezużyteczne
`

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) < 3 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := cmd(os.Args[1], os.Args[2], os.Args[3:]); err != nil {
		fmt.Fprintln(os.Stderr, "Błąd:", err)
		os.Exit(1)
	}
}

func cmd(dir, name string, args []string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "config.json")
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	ask := func(q node.Req) error {
		t, err := node.Ask(dir, q)
		if t != "" {
			fmt.Println(t)
		}
		return err
	}
	switch name {
	case "init", "join":
		c := &node.Config{Dir: dir, Role: "data", Seed: mesh.NewSeed()}
		fs.StringVar(&c.Name, "name", "", "nazwa serwera")
		fs.StringVar(&c.Listen, "listen", "127.0.0.1:7781", "adres nasłuchu")
		fs.StringVar(&c.Addr, "addr", "", "adres dla innych serwerów; pusty za NAT-em")
		fs.StringVar(&c.PgBin, "pg-bin", "", "katalog programów PostgreSQL")
		fs.StringVar(&c.PgLib, "pg-lib", "", "katalog bibliotek PostgreSQL")
		fs.StringVar(&c.Maria, "maria", "", "katalog MariaDB (domyślnie /opt/junk-db/maria)")
		fs.StringVar(&c.Mongo, "mongo", "", "katalog MongoDB (domyślnie /opt/junk-db/mongo)")
		fs.IntVar(&c.Shift, "port-shift", 0, "przesunięcie lokalnych portów baz")
		fs.Parse(args)
		if c.Name == "" {
			return fmt.Errorf("podaj -name")
		}
		if _, err := os.Stat(file); err == nil {
			return fmt.Errorf("%s już istnieje", file)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if name == "join" {
			// Po nieudanej próbie ten sam klucz, żeby w sieci nie został martwy serwer.
			seed := filepath.Join(dir, "seed")
			if b, err := os.ReadFile(seed); err == nil && len(b) == len(c.Seed) {
				c.Seed = b
			} else if err := os.WriteFile(seed, c.Seed, 0o600); err != nil {
				return err
			}
			defer func() {
				if _, err := os.Stat(file); err == nil {
					os.Remove(seed)
				}
			}()
			if err := node.Join(context.Background(), c, fs.Arg(0)); err != nil {
				return err
			}
		} else {
			c.DataKey = mesh.NewSeed()
			if k := os.Getenv("JDB_RESCUE"); k != "" {
				if c.DataKey, err = node.ParseRescue(k); err != nil {
					return err
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "bootstrap"), nil, 0o600); err != nil {
				return err
			}
		}
		return c.Save(file)
	case "apply-update": // tylko jednostka junk-db-update.service, jako root
		return update.Apply(version)
	case "update":
		v, err := node.Ask(dir, node.Req{Cmd: "update-check"})
		if err != nil {
			return err
		}
		if _, err = node.Ask(dir, node.Req{Cmd: "update", Name: v}); err != nil {
			return err
		}
		fmt.Println("Aktualizuję sieć do " + v + ", serwer po serwerze. Postęp pokaże status.")
		return nil
	case "run":
		node.Version = version
		c, err := node.Load(file)
		if err != nil {
			return err
		}
		n, err := node.New(c)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		_, e := os.Stat(filepath.Join(dir, "bootstrap"))
		return n.Run(ctx, e == nil)
	case "alone":
		c, err := node.Load(file)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Na serwerze %s zostanie cała sieć, a pozostałe serwery przestaną do niej należeć.\nRób to tylko, gdy przepadły na zawsze: działające razem dałyby dwie wersje baz.\nPrzepisz nazwę tego serwera:\n", c.Name)
		var again string
		if fmt.Scan(&again); again != c.Name {
			return fmt.Errorf("nazwa się nie zgadza, nic nie zmieniono")
		}
		t, err := node.Alone(c)
		if err != nil {
			return err
		}
		fmt.Printf("%s\nGotowe. Uruchom usługę: sudo systemctl start junk-db\n", t)
		return nil
	case "remove":
		if len(args) == 1 {
			return ask(node.Req{Cmd: name, Node: args[0]})
		}
	case "status":
		t, err := node.Ask(dir, node.Req{Cmd: "status"})
		if err != nil {
			return err
		}
		if slices.Contains(args, "-json") {
			fmt.Println(t)
			return nil
		}
		return show(t)
	case "invite":
		if len(args) == 1 {
			return ask(node.Req{Cmd: name, Role: args[0]})
		}
	case "create":
		port := fs.Int("port", 0, "port główny; następny służy do odczytu; 0 = pierwszy wolny")
		eng := fs.String("engine", "postgres", "postgres, mariadb albo mongodb")
		fast := fs.Bool("fast", false, "nie czekaj na kopię: szybciej, awaria może zabrać ostatnie sekundy")
		fs.Parse(args)
		if fs.NArg() == 2 {
			return ask(node.Req{Cmd: name, Engine: *eng, Name: fs.Arg(0), Members: strings.Split(fs.Arg(1), ","), Port: *port, Safe: !*fast})
		}
	case "restore":
		port := fs.Int("port", 0, "port główny; 0 = pierwszy wolny")
		fs.Parse(args)
		if fs.NArg() == 3 {
			return ask(node.Req{Cmd: name, From: fs.Arg(0), Name: fs.Arg(1), Members: strings.Split(fs.Arg(2), ","), Port: *port})
		}
	case "backup-to":
		keep := fs.Int("keep", 14, "ile ostatnich kopii każdej bazy zostawić")
		fs.Parse(args)
		if fs.NArg() == 1 {
			t := backup.Target{URL: fs.Arg(0), Keep: *keep}
			if !strings.HasPrefix(t.URL, "dir:") {
				fmt.Fprintln(os.Stderr, "Podaj klucz S3, a w drugiej linii sekret:")
				if _, err := fmt.Scan(&t.Key, &t.Secret); err != nil {
					return err
				}
			}
			return ask(node.Req{Cmd: name, Target: t})
		}
	case "backups", "rescue", "ca":
		return ask(node.Req{Cmd: name})
	case "backup":
		if len(args) == 1 {
			return ask(node.Req{Cmd: name, Name: args[0]})
		}
	case "url":
		if len(args) == 1 {
			return ask(node.Req{Cmd: name, Name: args[0]})
		}
	case "delete":
		if len(args) == 1 {
			fmt.Fprintf(os.Stderr, "Usunie bazę %s ze wszystkich serwerów. Przepisz jej nazwę:\n", args[0])
			var again string
			if fmt.Scan(&again); again != args[0] {
				return fmt.Errorf("nazwa się nie zgadza, nic nie usunięto")
			}
			return ask(node.Req{Cmd: "drop", Name: args[0]})
		}
	case "user", "user-delete", "site":
		if len(args) == 1 {
			return ask(node.Req{Cmd: name, Name: args[0]})
		}
	case "spare":
		if len(args) == 2 {
			q := node.Req{Cmd: name, Name: args[0]}
			if args[1] != "-" {
				q.Members = strings.Split(args[1], ",")
			}
			return ask(q)
		}
	case "members":
		if len(args) == 2 {
			return ask(node.Req{Cmd: name, Name: args[0], Members: strings.Split(args[1], ",")})
		}
	case "public":
		if len(args) == 5 {
			p, err := strconv.Atoi(args[2])
			if err != nil {
				return fmt.Errorf("zły port %s", args[2])
			}
			return ask(node.Req{Cmd: name, Name: args[0], Node: args[1], Port: p, Host: args[3], Allow: strings.Split(args[4], ",")})
		}
	case "public-off", "access-off":
		if len(args) == 2 {
			return ask(node.Req{Cmd: name, Name: args[0], Node: args[1]})
		}
	case "access":
		if len(args) == 2 {
			return ask(node.Req{Cmd: name, Name: args[0], Node: args[1]})
		}
	case "switch":
		if len(args) == 2 {
			return ask(node.Req{Cmd: name, Name: args[0], Node: args[1]})
		}
	}
	return fmt.Errorf("złe użycie\n%s", usage)
}

func show(t string) error {
	var s node.Status
	if err := json.Unmarshal([]byte(t), &s); err != nil {
		return err
	}
	who := func(id string) string {
		if p, ok := s.State.Nodes[id]; ok {
			return p.Name
		}
		return "brak"
	}
	fmt.Printf("Lider: %s\n\n", who(s.Leader))
	if u := s.State.Update; u != nil {
		if u.Error != "" {
			fmt.Printf("Aktualizacja do %s stanęła: %s\n\n", u.Version, u.Error)
		} else {
			fmt.Printf("Aktualizacja do %s, teraz: %s\n\n", u.Version, who(u.Node))
		}
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "SERWER\tROLA\tOSTATNIO")
	for id, p := range s.State.Nodes {
		seen := "nie odpowiada"
		if x, ok := s.Seen[id]; ok {
			seen = x.Seen.Format("15:04:05")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", p.Name, p.Role, seen)
	}
	fmt.Fprintln(w, "\nBAZA\tPORTY\tGŁÓWNY\tPEŁNA KOPIA\tZAPASOWE")
	for _, d := range s.State.DBs {
		var spare []string
		for _, id := range d.Spare {
			spare = append(spare, who(id))
		}
		fmt.Fprintf(w, "%s\t%d, %d\t%s\t%s\t%s\n", d.Name, d.Port, d.ReadPort, who(d.Primary), who(d.Sync), strings.Join(spare, ", "))
	}
	w.Flush()
	for id, x := range s.Seen {
		for name, d := range x.DBs {
			if d.Error != "" {
				fmt.Printf("\nUwaga: %s na %s: %s\n", name, who(id), d.Error)
			}
			if d.Backup != "" {
				fmt.Printf("\nUwaga: kopia zapasowa %s nieudana: %s\n", name, d.Backup)
			}
		}
	}
	return nil
}
