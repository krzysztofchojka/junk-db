// mongoclient ADRES [TEKST]: zapisuje TEKST i wypisuje całą kolekcję. Dla access.sh.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"
)

func main() {
	if err := run(); err != nil {
		fmt.Println("BŁĄD:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := context.WithTimeout(context.Background(), 25*time.Second)
	defer stop()
	u, err := connstring.ParseAndValidate(os.Args[1])
	if err != nil {
		return err
	}
	c, err := mongo.Connect(options.Client().ApplyURI(os.Args[1]).SetServerSelectionTimeout(6 * time.Second))
	if err != nil {
		return err
	}
	defer c.Disconnect(ctx)
	t := c.Database(u.Database).Collection("t")
	if len(os.Args) > 2 {
		// W transakcji, bo aplikacje też ich używają.
		s, err := c.StartSession()
		if err != nil {
			return err
		}
		defer s.EndSession(ctx)
		if _, err := s.WithTransaction(ctx, func(ctx context.Context) (any, error) { return t.InsertOne(ctx, bson.D{{Key: "s", Value: os.Args[2]}}) }); err != nil {
			return err
		}
	}
	cur, err := t.Find(ctx, bson.D{})
	if err != nil {
		return err
	}
	var l []struct{ S string }
	if err := cur.All(ctx, &l); err != nil {
		return err
	}
	var o []string
	for _, x := range l {
		o = append(o, x.S)
	}
	fmt.Println(strings.Join(o, " "))
	return nil
}
