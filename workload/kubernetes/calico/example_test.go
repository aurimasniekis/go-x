package calico_test

import (
	"fmt"
	"log"

	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/calico"
)

// An installation by the Tigera operator runs Felix in another namespace.
func ExampleNew() {
	n, err := calico.New(
		kubernetes.API{URL: "https://cluster.example.com:6443"},
		calico.WithDaemonSet("calico-system", "calico-node"),
	)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(n.Name())
	// Output: calico
}
