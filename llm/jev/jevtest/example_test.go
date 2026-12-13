package jevtest_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/llm/jev"
	"github.com/aurimasniekis/go-x/llm/jev/jevtest"
)

// A fake server scripts the answers a client gets and records what the
// client sent. In a test use jevtest.NewServer(t), which closes itself.
func ExampleServer() {
	s := jevtest.Start()
	defer s.Close()
	s.Enqueue(jevtest.OK("jev-test", 10, 1, map[string]jevtest.Answer{
		"spam": jevtest.Noul(0.97),
	}))

	c, _ := jev.New(jevtest.APIKey, jev.WithBaseURL(s.URL))
	q := jev.Noul("spam", "Is this message spam?")
	res, err := c.Decide(context.Background(), jev.Text("WIN A PRIZE"), q)
	if err != nil {
		fmt.Println(err)
		return
	}
	a, _ := q.Answer(res)
	fmt.Printf("spam=%.2f, server saw %d call for model %s\n", a.Probability, len(s.Calls()), s.Calls()[0].Model)
	// Output: spam=0.97, server saw 1 call for model jev-latest
}
