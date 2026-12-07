package main
import (
 "bytes"
 "context"
 "crypto/hmac"
 "crypto/rand"
 "crypto/sha256"
 "database/sql"
 "encoding/hex"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "log"
 "math/big"
 "net"
 "net/netip"
 "net/http"
 "net/url"
 "os"
 "strings"
 "time"
)
var errWakeDeferred = errors.New("wake receiver deferred delivery")
type wakeEnvelope struct {
 SchemaVersion int `json:"schema_version"`
 EventID string `json:"event_id"`
 AgentID string `json:"agent_id"`
 TaskID string `json:"task_id"`
 DeliveryID string `json:"delivery_id"`
 IssuedAt string `json:"issued_at"`
 ExpiresAt string `json:"expires_at"`
}
type wakeDispatchItem struct { EventID,AgentID,TaskID,DeliveryID,EndpointURL,KeyID string; Attempts int }
func (s *BusStore) runWakeDispatcher(ctx context.Context, dispatcherID string) {
 keys:=map[string]string{}
 if raw:=strings.TrimSpace(os.Getenv("BEE_WAKE_SIGNING_KEYS"));raw!="" { if err:=json.Unmarshal([]byte(raw),&keys);err!=nil {log.Printf("wake dispatcher disabled: invalid BEE_WAKE_SIGNING_KEYS: %v",err);return} }
 if len(keys)==0 {log.Printf("wake dispatcher disabled: no BEE_WAKE_SIGNING_KEYS configured");return}
 ticker:=time.NewTicker(time.Second);defer ticker.Stop()
 log.Printf("wake dispatcher started identity=%s",dispatcherID)
 for { select { case <-ctx.Done():return; case <-ticker.C:
  for i:=0;i<16;i++ { item,err:=s.leaseNextWake(ctx,dispatcherID);if err!=nil{log.Printf("wake lease error: %v",err);break};if item==nil{break}
   secret,ok:=keys[item.KeyID];if !ok||len(secret)<32{err=fmt.Errorf("missing or short signing key for key_id %q",item.KeyID)}else{err=deliverWake(ctx,*item,[]byte(secret))}
   s.finishWake(ctx,dispatcherID,item,err,8)
  }
 } }
}
func (s *BusStore) leaseNextWake(ctx context.Context, dispatcherID string) (*wakeDispatchItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	nowStr := formatUTC(now)
	if _, err := s.db.ExecContext(ctx, `UPDATE wake_outbox SET state='dead_letter',lease_owner='',lease_expires='',last_error='dispatcher lease expired after retry budget',updated_at=? WHERE state='leased' AND lease_expires<=? AND attempts>=8`, nowStr, nowStr); err != nil { return nil, err }
	cutoff := formatUTC(now.Add(-30 * time.Second))
	// A 2xx means accepted, not claimed. Reconcile still-claimable tasks after 30s.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE wake_outbox
		SET state=CASE WHEN attempts>=8 THEN 'dead_letter' ELSE 'pending' END,
		    next_attempt_at=?, last_error='reconciled: task remains claimable after wake acknowledgement', updated_at=?
		WHERE state='sent' AND updated_at<?
		  AND EXISTS (SELECT 1 FROM tasks t WHERE t.id=wake_outbox.task_id
		    AND (t.status='pending' OR (t.status='in_progress' AND t.lease_expires!='' AND t.lease_expires<=?)))
	`, nowStr, nowStr, cutoff, nowStr); err != nil {
		return nil, err
	}
	// One conditional UPDATE ... RETURNING is the cross-process lease primitive.
	// Competing dispatcher processes cannot both lease the same outbox row.
	var item wakeDispatchItem
	err := s.db.QueryRowContext(ctx, `
		UPDATE wake_outbox
		SET state='leased', lease_owner=?, lease_expires=?, attempts=attempts+1, updated_at=?
		WHERE event_id=(
			SELECT w.event_id FROM wake_outbox w
			JOIN agent_wake_configs c ON c.agent_id=w.agent_id
			WHERE c.enabled=1 AND (
				(w.state='pending' AND w.next_attempt_at<=?) OR
				(w.state='leased' AND w.lease_expires<=?)
			)
			ORDER BY w.next_attempt_at,w.created_at LIMIT 1
		)
		AND ((state='pending' AND next_attempt_at<=?) OR (state='leased' AND lease_expires<=?))
		RETURNING event_id,agent_id,task_id,delivery_id,attempts
	`, dispatcherID, formatUTC(now.Add(30*time.Second)), nowStr, nowStr, nowStr, nowStr, nowStr).
		Scan(&item.EventID,&item.AgentID,&item.TaskID,&item.DeliveryID,&item.Attempts)
	if errors.Is(err, sql.ErrNoRows) { return nil, nil }
	if err != nil { return nil, err }
	if err := s.db.QueryRowContext(ctx, `SELECT endpoint_url,key_id FROM agent_wake_configs WHERE agent_id=? AND enabled=1`, item.AgentID).Scan(&item.EndpointURL,&item.KeyID); err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *BusStore) finishWake(ctx context.Context, dispatcherID string,x *wakeDispatchItem,deliveryErr error,maxAttempts int) {
 s.mu.Lock();defer s.mu.Unlock();now:=formatUTC(s.currentTime())
 if errors.Is(deliveryErr,errWakeDeferred) {
  _,err:=s.db.ExecContext(ctx,`UPDATE wake_outbox SET state='pending',attempts=CASE WHEN attempts>0 THEN attempts-1 ELSE 0 END,next_attempt_at=?,lease_owner='',lease_expires='',last_error='receiver deferred: concurrency capacity',updated_at=? WHERE event_id=? AND state='leased' AND lease_owner=? AND lease_expires>?`,formatUTC(s.currentTime().Add(30*time.Second)),now,x.EventID,dispatcherID,now)
  if err!=nil{log.Printf("wake defer update event=%s: %v",x.EventID,err)}
  return
 }
 if deliveryErr==nil {_,err:=s.db.ExecContext(ctx,`UPDATE wake_outbox SET state='sent',lease_owner='',lease_expires='',last_error='',updated_at=? WHERE event_id=? AND state='leased' AND lease_owner=? AND lease_expires>?`,now,x.EventID,dispatcherID,now);if err!=nil{log.Printf("wake ack update event=%s: %v",x.EventID,err)};return}
 state:="pending";if x.Attempts>=maxAttempts{state="dead_letter"}
 _,err:=s.db.ExecContext(ctx,`UPDATE wake_outbox SET state=?,next_attempt_at=?,lease_owner='',lease_expires='',last_error=?,updated_at=? WHERE event_id=? AND state='leased' AND lease_owner=? AND lease_expires>?`,state,formatUTC(s.currentTime().Add(wakeRetryDelay(x.Attempts))),truncateRunes(deliveryErr.Error(),500),now,x.EventID,dispatcherID,now)
 if err!=nil{log.Printf("wake retry update event=%s: %v",x.EventID,err)}
}
func wakeRetryDelay(attempt int)time.Duration {if attempt<1{attempt=1};seconds:=1<<min(attempt-1,8);if seconds>300{seconds=300};jitter,err:=rand.Int(rand.Reader,big.NewInt(1000));if err!=nil{return time.Duration(seconds)*time.Second};return time.Duration(seconds)*time.Second+time.Duration(jitter.Int64())*time.Millisecond}

// isPublicWakeIP rejects both private networks and special-use ranges. Go's
// IP.IsPrivate alone is insufficient: for example, shared CGNAT space
// (100.64.0.0/10) is not classified as RFC1918 private.
func isPublicWakeIP(ip net.IP) bool {
 addr, ok := netip.AddrFromSlice(ip)
 if !ok { return false }
 addr = addr.Unmap()
 if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() ||
  addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() {
  return false
 }
 blocked := []netip.Prefix{
  netip.MustParsePrefix("0.0.0.0/8"),   // "this network" / non-routable
  netip.MustParsePrefix("100.64.0.0/10"), // shared address space / CGNAT
  netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
  netip.MustParsePrefix("192.0.2.0/24"),  // documentation
  netip.MustParsePrefix("192.88.99.0/24"),// deprecated 6to4 relay
  netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
  netip.MustParsePrefix("198.51.100.0/24"),// documentation
  netip.MustParsePrefix("203.0.113.0/24"),// documentation
  netip.MustParsePrefix("240.0.0.0/4"),   // reserved
  netip.MustParsePrefix("64:ff9b::/96"),  // NAT64 well-known prefix
  netip.MustParsePrefix("64:ff9b:1::/48"),// local-use NAT64
  netip.MustParsePrefix("100::/64"),      // discard-only
  netip.MustParsePrefix("2001::/23"),     // IETF protocol assignments
  netip.MustParsePrefix("2001:db8::/32"), // documentation
  netip.MustParsePrefix("2002::/16"),     // 6to4
  netip.MustParsePrefix("3fff::/20"),     // documentation
 }
 for _, prefix := range blocked { if prefix.Contains(addr) { return false } }
 return true
}
func deliverWake(ctx context.Context,x wakeDispatchItem,secret []byte)error {
 u,err:=url.Parse(x.EndpointURL);if err!=nil{return err};if u.Scheme!="https"||u.Hostname()==""||u.User!=nil{return errors.New("wake endpoint must be HTTPS without userinfo")}
 port:=u.Port();if port==""{port="443"};ips,err:=net.DefaultResolver.LookupIPAddr(ctx,u.Hostname());if err!=nil{return fmt.Errorf("resolve wake endpoint: %w",err)};if len(ips)==0{return errors.New("wake endpoint has no DNS records")}
 for _,item:=range ips{if !isPublicWakeIP(item.IP){return errors.New("wake endpoint resolves to a non-public or special-use address")}}
 pinned:=ips[0].IP.String();dialer:=&net.Dialer{Timeout:5*time.Second,KeepAlive:30*time.Second}
 transport:=&http.Transport{Proxy:nil,TLSHandshakeTimeout:5*time.Second,ResponseHeaderTimeout:5*time.Second,DialContext:func(ctx context.Context,network,address string)(net.Conn,error){host,p,err:=net.SplitHostPort(address);if err!=nil{return nil,err};if !strings.EqualFold(host,u.Hostname())||p!=port{return nil,errors.New("wake dial target changed")};return dialer.DialContext(ctx,network,net.JoinHostPort(pinned,port))}}
 defer transport.CloseIdleConnections();client:=&http.Client{Transport:transport,Timeout:10*time.Second,CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
 now:=time.Now().UTC();env:=wakeEnvelope{1,x.EventID,x.AgentID,x.TaskID,x.DeliveryID,now.Format(time.RFC3339),now.Add(2*time.Minute).Format(time.RFC3339)}
 body,err:=json.Marshal(env);if err!=nil{return err};timestamp:=fmt.Sprintf("%d",now.Unix());mac:=hmac.New(sha256.New,secret);_,_=mac.Write([]byte(timestamp+"\n"));_,_=mac.Write(body)
 req,err:=http.NewRequestWithContext(ctx,http.MethodPost,u.String(),bytes.NewReader(body));if err!=nil{return err};req.Header.Set("Content-Type","application/json");req.Header.Set("X-Bee-Wake-Key-ID",x.KeyID);req.Header.Set("X-Bee-Wake-Timestamp",timestamp);req.Header.Set("X-Bee-Wake-Signature",hex.EncodeToString(mac.Sum(nil)))
 resp,err:=client.Do(req);if err!=nil{return fmt.Errorf("deliver wake: %w",err)};defer resp.Body.Close();_,_=io.Copy(io.Discard,io.LimitReader(resp.Body,4096));if resp.StatusCode==http.StatusTooManyRequests{return errWakeDeferred};if resp.StatusCode<200||resp.StatusCode>=300{return fmt.Errorf("wake receiver returned HTTP %d",resp.StatusCode)};return nil
}
