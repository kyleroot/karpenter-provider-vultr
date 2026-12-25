/*
Copyright The karpenter-provider-vultr Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

func main() {
	listen := flag.String("listen", ":8443", "address to serve HTTPS on")
	cert := flag.String("tls-cert", "", "file with the TLS certificate")
	key := flag.String("tls-key", "", "file with its key")
	plans := flag.String("plans", "", "file with a response of GET /v2/plans; every plan in it is in stock")
	flag.Parse()

	apiKey := os.Getenv("VULTR_API_KEY")
	if apiKey == "" {
		log.Fatal("VULTR_API_KEY must hold the key to accept")
	}
	api, err := newAPI(*plans)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{
		Addr:              *listen,
		Handler:           NewHandler(api, apiKey, log.New(os.Stdout, "", log.LstdFlags|log.LUTC)),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(server.ListenAndServeTLS(*cert, *key))
}

// newAPI returns a fake with the plans in the file, all of them in stock in
// the region of its cluster.
func newAPI(plansFile string) (*fake.API, error) {
	f, err := os.Open(plansFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	plans, _, err := vultr.DecodePlansPage(f)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(plans))
	for _, p := range plans {
		ids = append(ids, p.ID)
	}
	api := fake.NewAPI()
	api.SetPlans(plans)
	api.SetAvailable("ewr", ids)
	return api, nil
}
