package ssl

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"tamestack/internal/config"
	"tamestack/internal/crypto"
	"tamestack/internal/db"
	"tamestack/internal/module"
	"tamestack/internal/osadapter"
	"tamestack/internal/ssh"
	"tamestack/internal/tasks"

	"github.com/google/uuid"
)

func sslDiscoveryCommandError(exitCode int, stderr []byte, commandErr error) error {
	if commandErr != nil {
		return fmt.Errorf("discover remote SSL certificates (exit %d): %s: %w", exitCode, strings.TrimSpace(string(stderr)), commandErr)
	}
	if exitCode != 0 {
		return fmt.Errorf("discover remote SSL certificates (exit %d): %s", exitCode, strings.TrimSpace(string(stderr)))
	}
	return nil
}

var domainRegex = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9\-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,}$`)

// Service manages SSL certificates and Let's Encrypt automation.
type Service struct {
	module.Base
	engine *tasks.Engine
}

// NewService instantiates SSL service and registers task handlers.
func NewService(cfg *config.AppConfig, database *db.DB, vault *crypto.Vault, pool *ssh.Pool, engine *tasks.Engine) *Service {
	s := &Service{
		Base:   module.Base{Cfg: cfg, Database: database, Vault: vault, Pool: pool},
		engine: engine,
	}

	engine.RegisterHandler("ssl_issue", s.handleIssueSSLTask)
	engine.RegisterHandler("ssl_renew", s.handleRenewSSLTask)
	engine.RegisterHandler("ssl_install_certbot", s.handleInstallCertbotTask)

	return s
}

// ListCertificates returns all SSL certificates for a server.
func (s *Service) ListCertificates(ctx context.Context, serverID string) ([]*db.SSLCertificateRecord, error) {
	return s.Database.ListSSLCertificates(ctx, serverID)
}

// GetMetrics returns statistics on certificate statuses.
func (s *Service) GetMetrics(ctx context.Context, serverID string) (*SSLMetrics, error) {
	certs, err := s.Database.ListSSLCertificates(ctx, serverID)
	if err != nil {
		return nil, err
	}

	metrics := &SSLMetrics{
		TotalCertificates: len(certs),
	}

	for _, c := range certs {
		switch c.Status {
		case "expired":
			metrics.ExpiredCount++
		case "expiring_soon":
			metrics.ExpiringSoonCount++
		default:
			metrics.ValidCount++
		}
	}

	return metrics, nil
}

// IssueCertificate queues a Let's Encrypt certificate issuance task.
func (s *Service) IssueCertificate(ctx context.Context, in IssueSSLInput) (*db.TaskRecord, error) {
	in.PrimaryDomain = strings.TrimSpace(strings.ToLower(in.PrimaryDomain))
	if !domainRegex.MatchString(in.PrimaryDomain) {
		return nil, fmt.Errorf("invalid domain name: %s", in.PrimaryDomain)
	}

	if in.Email == "" {
		in.Email = "admin@" + in.PrimaryDomain
	}
	if in.ChallengeType == "" {
		in.ChallengeType = "http-01"
	}

	payloadBytes, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}

	title := fmt.Sprintf("Issue Let's Encrypt SSL for %s", in.PrimaryDomain)
	return s.engine.Submit(in.ServerID, "ssl_issue", title, string(payloadBytes))
}

// RenewCertificate queues a renewal task for the certificate.
func (s *Service) RenewCertificate(ctx context.Context, certID string) (*db.TaskRecord, error) {
	cert, err := s.Database.GetSSLCertificate(ctx, certID)
	if err != nil {
		return nil, fmt.Errorf("certificate %s not found: %w", certID, err)
	}

	payloadMap := map[string]string{
		"cert_id":        cert.ID,
		"server_id":      cert.ServerID,
		"primary_domain": cert.PrimaryDomain,
	}
	payloadBytes, _ := json.Marshal(payloadMap)

	title := fmt.Sprintf("Renew SSL certificate for %s", cert.PrimaryDomain)
	return s.engine.Submit(cert.ServerID, "ssl_renew", title, string(payloadBytes))
}

// DeleteCertificate removes a certificate from the database.
func (s *Service) DeleteCertificate(ctx context.Context, certID string) error {
	return s.Database.DeleteSSLCertificate(ctx, certID)
}

func parseOpenSSLDate(dStr string) (*time.Time, error) {
	dStr = strings.TrimSpace(dStr)
	formats := []string{
		"Jan _2 15:04:05 2006 MST",
		"Jan  2 15:04:05 2006 MST",
		"Jan 2 15:04:05 2006 MST",
		"Jan _2 15:04:05 2006",
		"2006-01-02 15:04:05 MST",
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z07:00",
		time.RFC822,
		time.RFC1123,
		time.RFC3339,
	}
	for _, f := range formats {
		if t, err := time.Parse(f, dStr); err == nil {
			return &t, nil
		}
	}
	return nil, fmt.Errorf("unable to parse date: %s", dStr)
}

// DiscoverCertificates inspects certificates on the remote filesystem (Let's Encrypt live, renewals, and webserver configs)
// and synchronizes them with the SQLite database.
func (s *Service) DiscoverCertificates(ctx context.Context, serverID string) ([]*db.SSLCertificateRecord, error) {
	client, _, err := s.GetSSHClient(ctx, serverID)
	if err != nil {
		return nil, err
	}

	script := module.SudoPreamble + `
inspect_cert() {
    local cfile="$1"
    local kfile="$2"
    local dname="$3"

    if [ -z "$cfile" ]; then return; fi
    if ! do_sudo test -f "$cfile" 2>/dev/null; then return; fi

    local cert_text
    cert_text=$(do_sudo openssl x509 -in "$cfile" -noout -subject -issuer -startdate -enddate 2>/dev/null)
    if [ -z "$cert_text" ]; then return; fi

    if [ -z "$dname" ]; then
        dname=$(echo "$cert_text" | grep -i "subject=" | sed -E 's/.*(CN|commonName)\s*=\s*([^/,]+).*/\2/' | tr -d ' ')
    fi
    if [ -z "$dname" ] || [ "$dname" = "snakeoil" ]; then
        return
    fi

    local issuer
    issuer=$(echo "$cert_text" | grep -i "issuer=" | sed -E 's/.*(O|organizationName|CN|commonName)\s*=\s*([^/,]+).*/\2/' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')
    if [ -z "$issuer" ]; then
        issuer="Let's Encrypt"
    fi

    local not_before
    not_before=$(echo "$cert_text" | grep -i "notBefore=" | sed 's/notBefore=//' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')

    local not_after
    not_after=$(echo "$cert_text" | grep -i "notAfter=" | sed 's/notAfter=//' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')

    local sans
    sans=$(do_sudo openssl x509 -in "$cfile" -noout -text 2>/dev/null | grep -A1 "Subject Alternative Name:" | tail -n1 | tr -d ' ' | sed 's/DNS://g')

    if [ -z "$kfile" ]; then
        local cdir
        cdir=$(dirname "$cfile")
        if do_sudo test -f "$cdir/privkey.pem"; then
            kfile="$cdir/privkey.pem"
        elif do_sudo test -f "$cdir/privkey1.pem"; then
            kfile="$cdir/privkey1.pem"
        elif do_sudo test -f "${cfile%.*}.key"; then
            kfile="${cfile%.*}.key"
        fi
    fi

    echo "===CERT:$dname==="
    echo "CERT_PATH:$cfile"
    echo "KEY_PATH:$kfile"
    echo "ISSUER:$issuer"
    echo "NOT_BEFORE:$not_before"
    echo "NOT_AFTER:$not_after"
    echo "SANS:$sans"
}

SEEN_CERTS=""

# 1. Certbot / snap certbot / letsencrypt CLI inspection
for CB in certbot /snap/bin/certbot /usr/bin/certbot /usr/bin/letsencrypt /usr/local/bin/certbot /opt/certbot/bin/certbot; do
    if command -v "$CB" >/dev/null 2>&1 || [ -x "$CB" ]; then
        CB_OUT=$(do_sudo "$CB" certificates 2>/dev/null)
        if [ -n "$CB_OUT" ]; then
            while IFS= read -r line; do
                if echo "$line" | grep -qi "Certificate Path:"; then
                    cpath=$(echo "$line" | awk '{print $NF}')
                    if [ -n "$cpath" ]; then
                        case " $SEEN_CERTS " in
                            *" $cpath "*) ;;
                            *)
                                SEEN_CERTS="$SEEN_CERTS $cpath"
                                kpath=$(echo "$cpath" | sed 's/fullchain\.pem/privkey.pem/; s/cert\.pem/privkey.pem/')
                                inspect_cert "$cpath" "$kpath" ""
                                ;;
                        esac
                    fi
                fi
            done <<< "$CB_OUT"
        fi
        break
    fi
done

# 2. Check /etc/letsencrypt/renewal/*.conf
for rconf in $(do_sudo ls /etc/letsencrypt/renewal/*.conf 2>/dev/null); do
    cpath=$(do_sudo grep -E '^\s*(fullchain|cert)\s*=' "$rconf" 2>/dev/null | head -n1 | awk -F'=' '{print $2}' | tr -d ' ')
    kpath=$(do_sudo grep -E '^\s*privkey\s*=' "$rconf" 2>/dev/null | head -n1 | awk -F'=' '{print $2}' | tr -d ' ')
    dname=$(basename "$rconf" .conf)
    if [ -n "$cpath" ]; then
        case " $SEEN_CERTS " in
            *" $cpath "*) ;;
            *)
                SEEN_CERTS="$SEEN_CERTS $cpath"
                inspect_cert "$cpath" "$kpath" "$dname"
                ;;
        esac
    fi
done

# 3. Check /etc/letsencrypt/live/
for d in $(do_sudo ls -d /etc/letsencrypt/live/* 2>/dev/null); do
    domain=$(basename "$d")
    if [ "$domain" = "README" ]; then continue; fi
    for cname in fullchain.pem cert.pem; do
        cpath="$d/$cname"
        if do_sudo test -f "$cpath" 2>/dev/null; then
            case " $SEEN_CERTS " in
                *" $cpath "*) ;;
                *)
                    SEEN_CERTS="$SEEN_CERTS $cpath"
                    inspect_cert "$cpath" "$d/privkey.pem" "$domain"
                    ;;
            esac
            break
        fi
    done
done

# 4. Scan Apache configurations (including *-le-ssl.conf)
for conf in /etc/apache2/sites-enabled/*.conf /etc/apache2/sites-available/*.conf /etc/httpd/conf.d/*.conf /etc/apache2/conf.d/*.conf; do
    if do_sudo test -f "$conf" 2>/dev/null; then
        while IFS= read -r line; do
            cpath=$(echo "$line" | awk '{print $2}' | tr -d '";' | tr -d "'")
            if [ -n "$cpath" ]; then
                case " $SEEN_CERTS " in
                    *" $cpath "*) ;;
                    *)
                        SEEN_CERTS="$SEEN_CERTS $cpath"
                        kpath=$(do_sudo grep -E '^\s*SSLCertificateKeyFile' "$conf" 2>/dev/null | head -n1 | awk '{print $2}' | tr -d '";' | tr -d "'")
                        inspect_cert "$cpath" "$kpath" ""
                        ;;
                esac
            fi
        done < <(do_sudo grep -E '^\s*SSLCertificateFile' "$conf" 2>/dev/null)
    fi
done

# 5. Scan Nginx configurations
for conf in /etc/nginx/sites-enabled/* /etc/nginx/sites-available/* /etc/nginx/conf.d/*.conf; do
    if do_sudo test -f "$conf" 2>/dev/null; then
        while IFS= read -r line; do
            cpath=$(echo "$line" | awk '{print $2}' | tr -d '";' | tr -d "'")
            if [ -n "$cpath" ]; then
                case " $SEEN_CERTS " in
                    *" $cpath "*) ;;
                    *)
                        SEEN_CERTS="$SEEN_CERTS $cpath"
                        kpath=$(do_sudo grep -E '^\s*ssl_certificate_key' "$conf" 2>/dev/null | head -n1 | awk '{print $2}' | tr -d '";' | tr -d "'")
                        inspect_cert "$cpath" "$kpath" ""
                        ;;
                esac
            fi
        done < <(do_sudo grep -E '^\s*ssl_certificate\s+' "$conf" 2>/dev/null)
    fi
done

# 6. Scan /etc/ssl/certs/ for custom domain certs
for c in $(do_sudo find /etc/ssl/certs /etc/ssl/localcerts -maxdepth 2 -type f \( -name "*.crt" -o -name "*.pem" \) 2>/dev/null); do
    b=$(basename "$c")
    if [ "$b" = "ssl-cert-snakeoil.pem" ] || [ "$b" = "ca-certificates.crt" ]; then continue; fi
    case " $SEEN_CERTS " in
        *" $c "*) ;;
        *)
            SEEN_CERTS="$SEEN_CERTS $c"
            inspect_cert "$c" "" ""
            ;;
    esac
done
`
	out, stderr, exitCode, commandErr := client.NewCommand(script).WithSudo().Exec(ctx)
	if err := sslDiscoveryCommandError(exitCode, stderr, commandErr); err != nil {
		return nil, err
	}
	outStr := string(out)

	existingList, err := s.Database.ListSSLCertificates(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("load existing SSL certificates: %w", err)
	}
	existingMap := make(map[string]*db.SSLCertificateRecord)
	for _, c := range existingList {
		existingMap[c.PrimaryDomain] = c
	}

	sections := strings.Split(outStr, "===CERT:")
	for _, sec := range sections {
		sec = strings.TrimSpace(sec)
		if sec == "" {
			continue
		}
		parts := strings.SplitN(sec, "===", 2)
		if len(parts) < 2 {
			continue
		}
		domain := strings.TrimSpace(parts[0])
		lines := strings.Split(parts[1], "\n")

		var certPath, keyPath, issuer string
		var validFrom, validTo *time.Time
		var sans []string

		for _, line := range lines {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "CERT_PATH:") {
				certPath = strings.TrimPrefix(line, "CERT_PATH:")
			} else if strings.HasPrefix(line, "KEY_PATH:") {
				keyPath = strings.TrimPrefix(line, "KEY_PATH:")
			} else if strings.HasPrefix(line, "ISSUER:") {
				issuer = strings.TrimPrefix(line, "ISSUER:")
			} else if strings.HasPrefix(line, "issuer=") {
				issuer = strings.TrimPrefix(line, "issuer=")
			} else if strings.HasPrefix(line, "NOT_BEFORE:") {
				dStr := strings.TrimSpace(strings.TrimPrefix(line, "NOT_BEFORE:"))
				if t, err := parseOpenSSLDate(dStr); err == nil {
					validFrom = t
				}
			} else if strings.HasPrefix(line, "notBefore=") {
				dStr := strings.TrimSpace(strings.TrimPrefix(line, "notBefore="))
				if t, err := parseOpenSSLDate(dStr); err == nil {
					validFrom = t
				}
			} else if strings.HasPrefix(line, "NOT_AFTER:") {
				dStr := strings.TrimSpace(strings.TrimPrefix(line, "NOT_AFTER:"))
				if t, err := parseOpenSSLDate(dStr); err == nil {
					validTo = t
				}
			} else if strings.HasPrefix(line, "notAfter=") {
				dStr := strings.TrimSpace(strings.TrimPrefix(line, "notAfter="))
				if t, err := parseOpenSSLDate(dStr); err == nil {
					validTo = t
				}
			} else if strings.HasPrefix(line, "SANS:") {
				rawSans := strings.TrimPrefix(line, "SANS:")
				for _, s := range strings.Split(rawSans, ",") {
					s = strings.TrimSpace(s)
					if s != "" && s != domain {
						sans = append(sans, s)
					}
				}
			}
		}

		if domain == "" && len(sans) > 0 {
			domain = sans[0]
		}

		if domain == "" || certPath == "" {
			continue
		}

		daysRemaining := 90
		status := "valid"
		if validTo != nil {
			daysRemaining = int(time.Until(*validTo).Hours() / 24)
			if daysRemaining < 0 {
				status = "expired"
			} else if daysRemaining < 30 {
				status = "expiring_soon"
			}
		}
		if issuer == "" {
			issuer = "Let's Encrypt"
		}

		if existing, found := existingMap[domain]; found {
			existing.CertPath = certPath
			existing.KeyPath = keyPath
			existing.Issuer = issuer
			existing.ValidFrom = validFrom
			existing.ValidTo = validTo
			existing.DaysRemaining = daysRemaining
			existing.Status = status
			existing.SanDomains = sans
			existing.UpdatedAt = time.Now()
			if err := s.Database.SaveSSLCertificate(ctx, existing); err != nil {
				return nil, fmt.Errorf("update discovered SSL certificate for %s: %w", domain, err)
			}
		} else {
			now := time.Now()
			newCert := &db.SSLCertificateRecord{
				ID:            uuid.New().String(),
				ServerID:      serverID,
				PrimaryDomain: domain,
				SanDomains:    sans,
				CertPath:      certPath,
				KeyPath:       keyPath,
				Issuer:        issuer,
				ValidFrom:     validFrom,
				ValidTo:       validTo,
				DaysRemaining: daysRemaining,
				AutoRenew:     true,
				Status:        status,
				CreatedAt:     now,
				UpdatedAt:     now,
			}
			if err := s.Database.SaveSSLCertificate(ctx, newCert); err != nil {
				return nil, fmt.Errorf("save discovered SSL certificate for %s: %w", domain, err)
			}
		}
	}

	// Synchronize SSL status for matching sites in database.
	sites, err := s.Database.ListSites(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("load sites while synchronizing SSL status: %w", err)
	}
	allCerts, err := s.Database.ListSSLCertificates(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("reload discovered SSL certificates: %w", err)
	}
		for _, site := range sites {
			for _, cert := range allCerts {
				isMatch := strings.EqualFold(site.Domain, cert.PrimaryDomain)
				if !isMatch {
					for _, san := range cert.SanDomains {
						if strings.EqualFold(site.Domain, san) {
							isMatch = true
							break
						}
					}
				}
				if isMatch {
					site.SSLEnabled = true
					if cert.Issuer != "" {
						site.SSLProvider = cert.Issuer
					} else {
						site.SSLProvider = "letsencrypt"
					}
					if err := s.Database.SaveSite(ctx, site); err != nil {
						return nil, fmt.Errorf("save SSL status for site %s: %w", site.ID, err)
					}
					break
				}
			}
	}

	return s.Database.ListSSLCertificates(ctx, serverID)
}

// handleIssueSSLTask automates Certbot installation, domain challenge, and Nginx binding.
func (s *Service) handleIssueSSLTask(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	var in IssueSSLInput
	if err := json.Unmarshal([]byte(task.Payload), &in); err != nil {
		return "", fmt.Errorf("invalid payload: %w", err)
	}
	in.PrimaryDomain = strings.TrimSpace(strings.ToLower(in.PrimaryDomain))
	if !domainRegex.MatchString(in.PrimaryDomain) {
		return "", fmt.Errorf("invalid primary domain %q", in.PrimaryDomain)
	}

	logger.SetStep("Connecting to server and checking Certbot installation", 15)
	client, record, err := s.GetSSHClient(ctx, in.ServerID)
	if err != nil {
		return "", err
	}

	// Prefer the site's recorded web server and vhost path; fall back to the running server only
	// when no site metadata is available.
	var targetSite *db.SiteRecord
	preferredVHostPath := ""
	isApacheActive := false
	resolvedFromSite := false
	if in.SiteID != "" {
		site, siteErr := s.Database.GetSite(ctx, in.SiteID)
		if siteErr != nil {
			return "", fmt.Errorf("load site %s before SSL installation: %w", in.SiteID, siteErr)
		}
		if site == nil {
			return "", fmt.Errorf("site %s was not found", in.SiteID)
		}
		targetSite = site
		preferredVHostPath = site.VhostPath
		if site.WebServer != "" {
			ws := strings.ToLower(site.WebServer)
			resolvedFromSite = true
			isApacheActive = strings.Contains(ws, "apache") && !strings.Contains(ws, "nginx")
		}
	}
	if !resolvedFromSite {
		outWeb, _, _, _ := client.Exec(ctx, "systemctl is-active apache2 2>/dev/null || systemctl is-active httpd 2>/dev/null || true")
		isApacheActive = strings.TrimSpace(string(outWeb)) == "active"
		if !isApacheActive {
			outPgrep, _, _, _ := client.Exec(ctx, "pgrep -f 'apache2|httpd' 2>/dev/null || true")
			isApacheActive = strings.TrimSpace(string(outPgrep)) != ""
		}
	}

	// Verify certbot presence across standard system and snap locations.
	outCheck, _, codeCheck, _ := client.NewCommand("export PATH=$PATH:/snap/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin && (which certbot || which letsencrypt || test -x /snap/bin/certbot || test -x /usr/bin/certbot || test -x /usr/bin/letsencrypt)").Exec(ctx)
	if codeCheck != 0 || len(strings.TrimSpace(string(outCheck))) == 0 {
		logger.Info("Certbot is not installed. Installing certbot and plugins...")
		adapter, _, err := osadapter.DetectAndCreateAdapter(ctx, client)
		if err != nil {
			return "", fmt.Errorf("failed to detect OS for certbot install: %w", err)
		}
		plugin := "python3-certbot-nginx"
		if isApacheActive {
			plugin = "python3-certbot-apache"
		}
		if adapter.GetOSInfo().Family != osadapter.FamilyRhel {
			if _, err := adapter.UpdatePackageIndex(ctx, client); err != nil {
				return "", fmt.Errorf("failed to install certbot: %w", err)
			}
		}
		outInstall, err := adapter.InstallPackages(ctx, client, []string{"certbot", plugin})
		if err != nil {
			return "", fmt.Errorf("failed to install certbot: %s %v", outInstall, err)
		}
		logger.Info("Certbot successfully installed.")
	}

	logger.SetStep(fmt.Sprintf("Requesting Let's Encrypt certificate for %s", in.PrimaryDomain), 35)

	domainArgs := []string{"-d", in.PrimaryDomain}
	for _, san := range in.SanDomains {
		san = strings.TrimSpace(strings.ToLower(san))
		if san != "" && san != in.PrimaryDomain && domainRegex.MatchString(san) {
			domainArgs = append(domainArgs, "-d", san)
		}
	}

	var certbotCmd string
	if isApacheActive {
		certbotCmd = fmt.Sprintf(
			"export PATH=$PATH:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin && certbot certonly --apache --non-interactive --agree-tos --email %s %s 2>&1",
			ssh.ShellEscape(in.Email),
			strings.Join(domainArgs, " "),
		)
	} else {
		certbotCmd = fmt.Sprintf(
			"export PATH=$PATH:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin && certbot certonly --nginx --non-interactive --agree-tos --email %s %s 2>&1",
			ssh.ShellEscape(in.Email),
			strings.Join(domainArgs, " "),
		)
	}

	logger.Info(fmt.Sprintf("Executing certbot for %s...", in.PrimaryDomain))
	outCertbot, _, codeCertbot, errCertbot := client.NewCommand(certbotCmd).WithSudo().Exec(ctx)
	logger.Info(string(outCertbot))

	if errCertbot != nil || codeCertbot != 0 {
		return "", fmt.Errorf("Certbot verification failed (code %d):\n%s\nPlease ensure port 80 is open and domain points to %s",
			codeCertbot, string(outCertbot), record.Host)
	}

	certPath := fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", in.PrimaryDomain)
	keyPath := fmt.Sprintf("/etc/letsencrypt/live/%s/privkey.pem", in.PrimaryDomain)

	logger.SetStep("Verifying generated certificate files and expiration", 65)
	// Read certificate enddate via openssl.
	outDate, stderrDate, codeDate, errDate := client.NewCommandWithArgs("openssl", "x509", "-enddate", "-noout", "-in", certPath).WithSudo().Exec(ctx)
	if errDate != nil {
		return "", fmt.Errorf("certificate was issued but its validity could not be verified: %w", errDate)
	}
	if codeDate != 0 || !strings.Contains(string(outDate), "notAfter=") {
		return "", fmt.Errorf("certificate was issued but its validity could not be verified (exit %d): %s %s",
			codeDate, strings.TrimSpace(string(outDate)), strings.TrimSpace(string(stderrDate)))
	}
	dateStr := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(outDate)), "notAfter="))
	validTo, err := parseOpenSSLDate(dateStr)
	if err != nil {
		return "", fmt.Errorf("certificate was issued but its expiration date is invalid: %q: %w", dateStr, err)
	}
	if validTo == nil {
		return "", fmt.Errorf("certificate was issued but its expiration date is empty")
	}
	daysRemaining := int(time.Until(*validTo).Hours() / 24)
	if daysRemaining < 0 {
		return "", fmt.Errorf("issued certificate is already expired")
	}

	now := time.Now()
	certRecord := &db.SSLCertificateRecord{
		ID:            uuid.New().String(),
		ServerID:      in.ServerID,
		SiteID:        in.SiteID,
		PrimaryDomain: in.PrimaryDomain,
		SanDomains:    in.SanDomains,
		CertPath:      certPath,
		KeyPath:       keyPath,
		Issuer:        "Let's Encrypt",
		ValidFrom:     &now,
		ValidTo:       validTo,
		DaysRemaining: daysRemaining,
		AutoRenew:     in.AutoRenew,
		Status:        "valid",
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	logger.SetStep("Applying and validating web server SSL configuration", 80)
	rollback, err := applySSLVHost(ctx, sshSSLVHostRemote{client: client}, isApacheActive, in.PrimaryDomain, certPath, keyPath, preferredVHostPath)
	if err != nil {
		return "", fmt.Errorf("certificate was issued but web server SSL configuration failed: %w", err)
	}

	logger.SetStep("Saving issued certificate record", 92)
	if err := s.Database.SaveSSLCertificate(ctx, certRecord); err != nil {
		if rollbackErr := rollback(); rollbackErr != nil {
			return "", fmt.Errorf("save SSL certificate record: %v; web server rollback failed: %w", err, rollbackErr)
		}
		return "", fmt.Errorf("save SSL certificate record: %w", err)
	}

	// Persist the site's SSL flag only after the vhost has passed configtest/reload and
	// the certificate record is durable. A failed DB update restores the previous vhost.
	if targetSite == nil {
		sites, listErr := s.Database.ListSites(ctx, in.ServerID)
		if listErr != nil {
			rollbackErr := rollback()
			deleteErr := s.Database.DeleteSSLCertificate(ctx, certRecord.ID)
			if rollbackErr != nil || deleteErr != nil {
				return "", fmt.Errorf("list sites after SSL install: %v; web server rollback: %v; certificate record cleanup: %v", listErr, rollbackErr, deleteErr)
			}
			return "", fmt.Errorf("list sites after SSL install: %w", listErr)
		}
		for _, site := range sites {
			if strings.EqualFold(site.Domain, in.PrimaryDomain) {
				targetSite = site
				break
			}
		}
	}
	if targetSite != nil {
		targetSite.SSLEnabled = true
		targetSite.SSLProvider = "letsencrypt"
		if err := s.Database.SaveSite(ctx, targetSite); err != nil {
			rollbackErr := rollback()
			deleteErr := s.Database.DeleteSSLCertificate(ctx, certRecord.ID)
			if rollbackErr != nil || deleteErr != nil {
				return "", fmt.Errorf("save site's SSL status: %v; web server rollback: %v; certificate record cleanup: %v", err, rollbackErr, deleteErr)
			}
			return "", fmt.Errorf("save site's SSL status: %w", err)
		}
	}
	logger.SetStep("SSL certificate issued successfully", 100)
	return fmt.Sprintf("SSL certificate successfully issued for %s (Expires in %d days)", in.PrimaryDomain, daysRemaining), nil
}

// handleRenewSSLTask executes Certbot renewal for the certificate.
func (s *Service) handleRenewSSLTask(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	var payload struct {
		CertID        string `json:"cert_id"`
		ServerID      string `json:"server_id"`
		PrimaryDomain string `json:"primary_domain"`
	}
	if err := json.Unmarshal([]byte(task.Payload), &payload); err != nil {
		return "", fmt.Errorf("invalid payload: %w", err)
	}

	logger.SetStep("Connecting to server", 20)
	client, _, err := s.GetSSHClient(ctx, payload.ServerID)
	if err != nil {
		return "", err
	}

	logger.SetStep(fmt.Sprintf("Executing renewal for %s", payload.PrimaryDomain), 50)
	renewScript := fmt.Sprintf(module.SudoPreamble+`
CB_BIN="certbot"
for b in certbot /snap/bin/certbot /usr/bin/certbot /usr/bin/letsencrypt /usr/local/bin/certbot /opt/certbot/bin/certbot; do
    if command -v "$b" >/dev/null 2>&1 || [ -x "$b" ]; then
        CB_BIN="$b"
        break
    fi
done

DOM=%s
CERT_NAME="$DOM"
if do_sudo test -f "/etc/letsencrypt/renewal/${DOM}.conf" 2>/dev/null; then
    CERT_NAME="$DOM"
else
    FOUND_NAME=$(do_sudo ls /etc/letsencrypt/renewal/*"${DOM}"*.conf 2>/dev/null | head -n1)
    if [ -n "$FOUND_NAME" ]; then
        CERT_NAME=$(basename "$FOUND_NAME" .conf)
    fi
fi

OUT=$(do_sudo "$CB_BIN" renew --cert-name "$CERT_NAME" --non-interactive 2>&1)
EXIT_CODE=$?

if [ $EXIT_CODE -ne 0 ]; then
    OUT=$(do_sudo "$CB_BIN" renew --non-interactive 2>&1)
    EXIT_CODE=$?
fi

echo "$OUT"
exit $EXIT_CODE
`, ssh.ShellEscape(payload.PrimaryDomain))

	out, _, code, err := client.NewCommand(renewScript).WithSudo().Exec(ctx)
	logger.Info(string(out))

	if err != nil || code != 0 {
		return "", fmt.Errorf("certbot renewal failed: %s", string(out))
	}

	logger.SetStep("Reloading web servers", 80)
	_, _, _, _ = client.NewCommand("systemctl reload nginx 2>/dev/null || true; systemctl reload apache2 2>/dev/null || systemctl reload httpd 2>/dev/null || true").WithSudo().Exec(ctx)

	// Recalculate days remaining.
	checkCertCmd := fmt.Sprintf(module.SudoPreamble+`for c in /etc/letsencrypt/live/%s/fullchain.pem /etc/letsencrypt/live/%s/cert.pem; do
    if do_sudo test -f "$c" 2>/dev/null; then
        do_sudo openssl x509 -enddate -noout -in "$c" 2>/dev/null
        break
    fi
done
`, ssh.ShellEscape(payload.PrimaryDomain), ssh.ShellEscape(payload.PrimaryDomain))

	outDate, _, codeDate, _ := client.NewCommand(checkCertCmd).WithSudo().Exec(ctx)
	if codeDate == 0 && strings.Contains(string(outDate), "notAfter=") {
		dateStr := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(outDate)), "notAfter="))
		if t, err := parseOpenSSLDate(dateStr); err == nil && t != nil {
			certRecord, _ := s.Database.GetSSLCertificate(ctx, payload.CertID)
			if certRecord != nil {
				certRecord.ValidTo = t
				certRecord.DaysRemaining = int(time.Until(*t).Hours() / 24)
				certRecord.Status = "valid"
				_ = s.Database.SaveSSLCertificate(ctx, certRecord)
			}
		}
	}

	logger.SetStep("Renewal completed", 100)
	return fmt.Sprintf("Certificate for %s renewed successfully", payload.PrimaryDomain), nil
}
