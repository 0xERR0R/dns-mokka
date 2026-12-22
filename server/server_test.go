package server

import (
	"fmt"
	"net"
	"os"
	"time"

	"github.com/0xERR0R/dns-mokka/config"
	"github.com/miekg/dns"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	log "github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
)

var (
	sut *Server
)

const address = ":55555"

var _ = BeforeSuite(func() {
	os.Setenv("MOKKA_LISTEN_ADDRESS", address)
	os.Setenv("MOKKA_RULE_2", `A g/NOERROR("A 1.2.3.5 1")`)
	os.Setenv("MOKKA_RULE_1", `A google/NOERROR("A 1.2.3.4 123")`)
	os.Setenv("MOKKA_RULE_3", `A delay.com/delay(NOERROR("A 1.1.1.1 100"), "100ms")`)
	os.Setenv("MOKKA_RULE_4", `A unknown/NXDOMAIN()`)

	cfg, err := config.ReadConfig()
	Expect(err).Should(Succeed())

	log.Infof("%+v", cfg)

	sut, err = NewServer(cfg)

	Expect(err).Should(Succeed())

	logger := log.StandardLogger()
	previousHooks := logger.ReplaceHooks(make(log.LevelHooks))
	defer logger.ReplaceHooks(previousHooks)
	hook := test.NewGlobal()
	sut.Start()
	DeferCleanup(sut.Stop)

	// Wait for the same readiness signal as container clients.
	ready := HaveField("Message", "DNS-Mokka ready")
	Eventually(hook.AllEntries, "5s").Should(ContainElement(ready))
	entries := hook.AllEntries()
	for i, entry := range entries {
		if entry.Message == "DNS-Mokka ready" {
			Expect(entries[:i]).To(ContainElements(
				HaveField("Message", HavePrefix("UDP server is up and running")),
				HaveField("Message", HavePrefix("TCP server is up and running")),
			))
			Expect(entries[i+1:]).NotTo(ContainElement(ready))
			break
		}
	}
})

var _ = Describe("Server", func() {
	When("DNS request is performed over UDP", func() {
		Context("first rule", func() {
			It("should return expected result", func() {
				msg := new(dns.Msg)
				msg.SetQuestion(dns.Fqdn("google.de."), dns.TypeA)

				resp, err := requestServer(msg, "udp")
				Expect(err).Should(Succeed())
				Expect(resp.Answer).Should(BeDNSRecord("google.de.", dns.TypeA, 123, "1.2.3.4"))
			})
		})
		Context("second rule", func() {
			It("should return expected result", func() {
				msg := new(dns.Msg)
				msg.SetQuestion(dns.Fqdn("domainwithg."), dns.TypeA)

				resp, err := requestServer(msg, "udp")
				start := time.Now()
				Expect(err).Should(Succeed())
				Expect(resp.Answer).Should(BeDNSRecord("domainwithg.", dns.TypeA, 1, "1.2.3.5"))
				Expect(time.Since(start)).Should(BeNumerically("<", 1*time.Millisecond))
			})

			It("should ignore case", func() {
				msg := new(dns.Msg)
				msg.SetQuestion(dns.Fqdn("domAINwithG"), dns.TypeA)

				resp, err := requestServer(msg, "udp")
				start := time.Now()
				Expect(err).Should(Succeed())
				Expect(resp.Answer).Should(BeDNSRecord("domAINwithG.", dns.TypeA, 1, "1.2.3.5"))
				Expect(time.Since(start)).Should(BeNumerically("<", 1*time.Millisecond))
			})
		})
		Context("third rule with delay", func() {
			It("should return expected result after delay", func() {
				msg := new(dns.Msg)
				msg.SetQuestion(dns.Fqdn("delay.com"), dns.TypeA)

				start := time.Now()
				resp, err := requestServer(msg, "udp")
				Expect(err).Should(Succeed())
				Expect(resp.Answer).Should(BeDNSRecord("delay.com.", dns.TypeA, 100, "1.1.1.1"))

				Expect(time.Since(start)).Should(BeNumerically(">", 100*time.Millisecond))
			})
		})

		Context("forth rule with NXDOMAIN", func() {
			It("should return NXDOMAIN", func() {
				msg := new(dns.Msg)
				msg.SetQuestion(dns.Fqdn("unknown.com"), dns.TypeA)
				resp, err := requestServer(msg, "udp")
				Expect(err).Should(Succeed())
				Expect(resp.Rcode).Should(Equal(dns.RcodeNameError))
			})
		})
		Context("no rule matches", func() {
			It("should return NXDOMAIN", func() {
				msg := new(dns.Msg)
				msg.SetQuestion(dns.Fqdn("unmatched.com"), dns.TypeA)
				resp, err := requestServer(msg, "udp")
				Expect(err).Should(Succeed())
				Expect(resp.Rcode).Should(Equal(dns.RcodeNameError))
			})
		})
	})

	When("DNS request is performed over TCP", func() {
		It("should return expected result", func() {
			msg := new(dns.Msg)
			msg.SetQuestion(dns.Fqdn("google.de."), dns.TypeA)

			resp, err := requestServer(msg, "tcp")
			Expect(err).Should(Succeed())
			Expect(resp.Answer).Should(BeDNSRecord("google.de.", dns.TypeA, 123, "1.2.3.4"))
		})
	})
})

func requestServer(request *dns.Msg, network string) (*dns.Msg, error) {
	var response *dns.Msg

	switch network {
	case "udp":
		conn, err := net.Dial("udp", address)
		if err != nil {
			return nil, fmt.Errorf("could not connect to server: %w", err)
		}
		defer conn.Close()

		msg, err := request.Pack()
		if err != nil {
			return nil, fmt.Errorf("can't pack request: %w", err)
		}

		_, err = conn.Write(msg)
		if err != nil {
			return nil, fmt.Errorf("can't send request to server: %w", err)
		}

		out := make([]byte, 1024)

		if _, err := conn.Read(out); err == nil {
			response = new(dns.Msg)
			err := response.Unpack(out)

			if err != nil {
				return nil, fmt.Errorf("can't unpack response: %w", err)
			}
		} else {
			return nil, fmt.Errorf("could not read from connection: %w", err)
		}
	case "tcp":
		c := dns.Client{Net: "tcp"}
		resp, _, err := c.Exchange(request, address)
		if err != nil {
			return nil, fmt.Errorf("could not exchange request: %w", err)
		}
		response = resp
	}

	return response, nil
}
