package parser

import (
	"net"
	"reflect"
	"strings"
	"testing"
)

func TestParsePorts(t *testing.T) {
	tests := []struct {
		name            string
		expr            string
		want            []int
		wantErr         bool
		wantErrContains []string
	}{
		// 正常场景
		{
			name: "single port",
			expr: "80",
			want: []int{80},
		},
		{
			name: "multiple ports sorted",
			expr: "443,80,22",
			want: []int{22, 80, 443},
		},
		{
			name: "port range",
			expr: "80-83",
			want: []int{80, 81, 82, 83},
		},
		{
			name: "mixed with deduplication",
			expr: "80,443,79-82,80",
			want: []int{79, 80, 81, 82, 443},
		},
		{
			name: "spaces around items",
			expr: " 80 , 443 , 90-92 , 443 ",
			want: []int{80, 90, 91, 92, 443},
		},
		{
			name: "spaces around range hyphen",
			expr: "90 - 92",
			want: []int{90, 91, 92},
		},
		{
			name: "boundary ports",
			expr: "1,65535",
			want: []int{1, 65535},
		},
		{
			name: "single port range equals one port",
			expr: "8080-8080",
			want: []int{8080},
		},

		// 非法输入
		{
			name:    "empty input",
			expr:    "",
			wantErr: true,
		},
		{
			name:    "blank input",
			expr:    "   ",
			wantErr: true,
		},
		{
			name:    "port zero",
			expr:    "0",
			wantErr: true,
		},
		{
			name:    "port out of range",
			expr:    "65536",
			wantErr: true,
		},
		{
			name:    "negative port",
			expr:    "-1",
			wantErr: true,
		},
		{
			name:    "range start zero",
			expr:    "0-10",
			wantErr: true,
		},
		{
			name:    "range end out of range",
			expr:    "65530-65536",
			wantErr: true,
		},
		{
			name:    "range start greater than end",
			expr:    "90-80",
			wantErr: true,
		},
		{
			name:    "too many hyphens",
			expr:    "80-90-100",
			wantErr: true,
		},
		{
			name:    "missing range end",
			expr:    "80-",
			wantErr: true,
		},
		{
			name:    "missing range start",
			expr:    "-80",
			wantErr: true,
		},
		{
			name:    "non numeric port",
			expr:    "abc",
			wantErr: true,
		},
		{
			name:    "non numeric range",
			expr:    "80-abc",
			wantErr: true,
		},
		{
			name:            "invalid token among valid ones",
			expr:            "80,abc,443",
			want:            []int{80, 443},
			wantErr:         true,
			wantErrContains: []string{`invalid port: "abc"`},
		},
		{
			name:            "multiple invalid tokens keep valid ports",
			expr:            "80,abc,100-90,443,xyz",
			want:            []int{80, 443},
			wantErr:         true,
			wantErrContains: []string{`invalid port: "abc"`, `invalid port range: "100-90"`, `invalid port: "xyz"`},
		},
		{
			name:            "all invalid ports return error",
			expr:            "abc,70000",
			wantErr:         true,
			wantErrContains: []string{`invalid port: "abc"`, `port out of range: 70000`},
		},
		{
			name:            "empty token",
			expr:            "80,,443",
			want:            []int{80, 443},
			wantErr:         true,
			wantErrContains: []string{`invalid port: ""`},
		},
		{
			name:            "trailing comma",
			expr:            "80,",
			want:            []int{80},
			wantErr:         true,
			wantErrContains: []string{`invalid port: ""`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePorts(tc.expr)

			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParsePorts(%q) = %v, want %v", tc.expr, got, tc.want)
			}

			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParsePorts(%q) expected error, got nil", tc.expr)
				}
				for _, sub := range tc.wantErrContains {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("ParsePorts(%q) error = %q, want contains %q", tc.expr, err.Error(), sub)
					}
				}
				return
			}

			if err != nil {
				t.Fatalf("ParsePorts(%q) unexpected error: %v", tc.expr, err)
			}
		})
	}
}

func TestParseTargets(t *testing.T) {
	tests := []struct {
		name            string
		expr            string
		want            []string
		wantErr         bool
		wantErrContains []string
	}{
		// 正常场景
		{
			name: "single ipv4",
			expr: "192.168.1.1",
			want: []string{"192.168.1.1"},
		},
		{
			name: "multiple ipv4 with spaces and dedup",
			expr: " 192.168.1.1 , 10.0.0.1 , 192.168.1.1 ",
			want: []string{"192.168.1.1", "10.0.0.1"},
		},
		{
			name: "single ipv6 normalized and deduped",
			expr: "0:0:0:0:0:0:0:1,::1",
			want: []string{"::1"},
		},
		{
			name: "cidr /30 removes network and broadcast",
			expr: "192.168.1.0/30",
			want: []string{"192.168.1.1", "192.168.1.2"},
		},
		{
			name: "cidr /31 keeps both addresses",
			expr: "192.168.1.4/31",
			want: []string{"192.168.1.4", "192.168.1.5"},
		},
		{
			name: "cidr /32 keeps single address",
			expr: "192.168.1.5/32",
			want: []string{"192.168.1.5"},
		},
		{
			name: "overlap dedup between ip and cidr",
			expr: "192.168.1.1,192.168.1.0/30",
			want: []string{"192.168.1.1", "192.168.1.2"},
		},

		// 非法与混合场景
		{
			name:            "empty input",
			expr:            "",
			wantErr:         true,
			wantErrContains: []string{"targets is null"},
		},
		{
			name:            "blank input",
			expr:            "   ",
			wantErr:         true,
			wantErrContains: []string{"targets is null"},
		},
		{
			name:            "invalid token among valid targets",
			expr:            "192.168.1.1,,10.0.0.1",
			want:            []string{"192.168.1.1", "10.0.0.1"},
			wantErr:         true,
			wantErrContains: []string{`invalid target: ""`},
		},
		{
			name:            "trailing comma",
			expr:            "192.168.1.1,",
			want:            []string{"192.168.1.1"},
			wantErr:         true,
			wantErrContains: []string{`invalid target: ""`},
		},
		{
			name:            "ipv6 cidr rejected while valid targets kept",
			expr:            "192.168.1.1,2001:db8::/120,10.0.0.1",
			want:            []string{"192.168.1.1", "10.0.0.1"},
			wantErr:         true,
			wantErrContains: []string{`invalid cidr: "2001:db8::/120"`},
		},
		{
			name:            "too large cidr rejected",
			expr:            "10.0.0.0/15",
			wantErr:         true,
			wantErrContains: []string{`invalid cidr: "10.0.0.0/15"`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTargets(tc.expr)

			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseTargets(%q) = %v, want %v", tc.expr, got, tc.want)
			}

			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseTargets(%q) expected error, got nil", tc.expr)
				}
				for _, sub := range tc.wantErrContains {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("ParseTargets(%q) error = %q, want contains %q", tc.expr, err.Error(), sub)
					}
				}
				return
			}

			if err != nil {
				t.Fatalf("ParseTargets(%q) unexpected error: %v", tc.expr, err)
			}
		})
	}
}

// TestParseTargetsLocalhost 验证域名解析分支，仅使用本机 hosts，不依赖外部网络。
func TestParseTargetsLocalhost(t *testing.T) {
	got, err := ParseTargets("localhost")
	if err != nil {
		t.Fatalf("ParseTargets(%q) unexpected error: %v", "localhost", err)
	}
	if len(got) == 0 {
		t.Fatalf("ParseTargets(%q) returned no addresses", "localhost")
	}
	for _, ip := range got {
		if net.ParseIP(ip) == nil {
			t.Errorf("ParseTargets(%q) returned non-IP %q", "localhost", ip)
		}
	}
}

func TestExpandCIDR(t *testing.T) {
	tests := []struct {
		name            string
		cidr            string
		want            []string
		wantErrContains string
	}{
		{
			name: "ipv4 /30 excludes network and broadcast",
			cidr: "192.168.1.0/30",
			want: []string{"192.168.1.1", "192.168.1.2"},
		},
		{
			name: "ipv4 /31 keeps both addresses",
			cidr: "192.168.1.4/31",
			want: []string{"192.168.1.4", "192.168.1.5"},
		},
		{
			name: "ipv4 /32 keeps single address",
			cidr: "192.168.1.5/32",
			want: []string{"192.168.1.5"},
		},
		{
			name:            "ipv6 cidr unsupported",
			cidr:            "2001:db8::/120",
			wantErrContains: "only ipv4 cidr is supported",
		},
		{
			name:            "mask smaller than /16 rejected",
			cidr:            "10.0.0.0/15",
			wantErrContains: "cidr mask too large",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, ipNet, err := net.ParseCIDR(tc.cidr)
			if err != nil {
				t.Fatalf("net.ParseCIDR(%q) unexpected error: %v", tc.cidr, err)
			}

			got, err := expandCIDR(ipNet)

			if tc.wantErrContains != "" {
				if err == nil {
					t.Fatalf("expandCIDR(%q) expected error, got nil", tc.cidr)
				}
				if !strings.Contains(err.Error(), tc.wantErrContains) {
					t.Errorf("expandCIDR(%q) error = %q, want contains %q", tc.cidr, err.Error(), tc.wantErrContains)
				}
				if got != nil {
					t.Errorf("expandCIDR(%q) expected nil ips on error, got %v", tc.cidr, got)
				}
				return
			}

			if err != nil {
				t.Fatalf("expandCIDR(%q) unexpected error: %v", tc.cidr, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("expandCIDR(%q) = %v, want %v", tc.cidr, got, tc.want)
			}
		})
	}

	t.Run("ipv4 /24 expands to 254 hosts without mutating ipNet", func(t *testing.T) {
		_, ipNet, err := net.ParseCIDR("10.0.0.0/24")
		if err != nil {
			t.Fatalf("net.ParseCIDR unexpected error: %v", err)
		}
		before := ipNet.String()

		got, err := expandCIDR(ipNet)
		if err != nil {
			t.Fatalf("expandCIDR unexpected error: %v", err)
		}
		if len(got) != 254 {
			t.Fatalf("len(expandCIDR) = %d, want 254", len(got))
		}
		if got[0] != "10.0.0.1" || got[len(got)-1] != "10.0.0.254" {
			t.Errorf("expandCIDR range = [%s..%s], want [10.0.0.1..10.0.0.254]", got[0], got[len(got)-1])
		}
		if ipNet.String() != before {
			t.Errorf("expandCIDR mutated ipNet: before %q, after %q", before, ipNet.String())
		}
	})
}

func TestIncIP(t *testing.T) {
	tests := []struct {
		name string
		ip   string
		want string
	}{
		{
			name: "no carry",
			ip:   "192.168.1.1",
			want: "192.168.1.2",
		},
		{
			name: "carry at octet boundary",
			ip:   "192.168.1.255",
			want: "192.168.2.0",
		},
		{
			name: "carry across multiple octets",
			ip:   "192.168.255.255",
			want: "192.169.0.0",
		},
		{
			name: "overflow wraps to zero",
			ip:   "255.255.255.255",
			want: "0.0.0.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ip := net.ParseIP(tc.ip).To4()
			if ip == nil {
				t.Fatalf("net.ParseIP(%q).To4() returned nil", tc.ip)
			}

			incIP(ip)

			if got := ip.String(); got != tc.want {
				t.Errorf("incIP(%q) = %q, want %q", tc.ip, got, tc.want)
			}
		})
	}
}
