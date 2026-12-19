package relay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/client"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// The peer zone ops (transport.PeerZones) run over the open socket, or HTTPS
// without one, like every other op. None is resent after a socket drop
// (resendable): join_peer_zone consumes its token and delete_by_tag's count
// would read 0 the second time; a caller that sees an error runs the op
// again itself, every one but invite_peer_host and join_peer_zone being
// idempotent.

// mapPeerError is MapError plus NOT_FOUND (demote_peer_host of a non-member,
// add_peer_reader of an id that is no registered phone) as
// transport.ErrNotFound.
func mapPeerError(err error) error {
	var pe *client.Error
	if errors.As(err, &pe) && pe.E.GetCode() == relayv1.ErrorCode_ERROR_CODE_NOT_FOUND {
		return fmt.Errorf("%w: %w", transport.ErrNotFound, err)
	}
	return MapError(err)
}

// peerDo runs one peer op named name and wraps its mapped error.
func (t *Transport) peerDo(ctx context.Context, name string, req *relayv1.Request) (*relayv1.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resp, err := t.doMapped(ctx, req, mapPeerError)
	if err != nil {
		return nil, fmt.Errorf("relay: %s: %w", name, err)
	}
	return resp, nil
}

// peerOk runs one peer op whose only answer is Ok: any other answer, a
// decodable one included, is an error.
func (t *Transport) peerOk(ctx context.Context, name string, req *relayv1.Request) error {
	resp, err := t.peerDo(ctx, name, req)
	if err != nil {
		return err
	}
	if resp.GetOk() == nil {
		return fmt.Errorf("relay: %s: answer is no Ok: %T", name, resp.GetResult())
	}
	return nil
}

// CreatePeerZone implements transport.PeerZones.
func (t *Transport) CreatePeerZone(ctx context.Context, zone string) error {
	err := t.peerOk(ctx, "create_peer_zone", &relayv1.Request{Op: &relayv1.Request_CreatePeerZone{
		CreatePeerZone: &relayv1.CreatePeerZone{Zone: zone}}})
	return err
}

// InvitePeerHost implements transport.PeerZones.
func (t *Transport) InvitePeerHost(ctx context.Context, zone string) (string, time.Time, error) {
	resp, err := t.peerDo(ctx, "invite_peer_host", &relayv1.Request{Op: &relayv1.Request_InvitePeerHost{
		InvitePeerHost: &relayv1.InvitePeerHost{Zone: zone}}})
	if err != nil {
		return "", time.Time{}, err
	}
	inv := resp.GetPeerInvite()
	if inv == nil || inv.GetToken() == "" {
		return "", time.Time{}, fmt.Errorf("relay: invite_peer_host: answer without an invite token: %T", resp.GetResult())
	}
	return inv.GetToken(), relayTime(inv.GetExpiresAtMs()), nil
}

// JoinPeerZone implements transport.PeerZones.
func (t *Transport) JoinPeerZone(ctx context.Context, zone, token string) error {
	err := t.peerOk(ctx, "join_peer_zone", &relayv1.Request{Op: &relayv1.Request_JoinPeerZone{
		JoinPeerZone: &relayv1.JoinPeerZone{Zone: zone, Token: token}}})
	return err
}

// RemovePeerHost implements transport.PeerZones.
func (t *Transport) RemovePeerHost(ctx context.Context, zone, hub string) error {
	err := t.peerOk(ctx, "remove_peer_host", &relayv1.Request{Op: &relayv1.Request_RemovePeerHost{
		RemovePeerHost: &relayv1.RemovePeerHost{Zone: zone, HubDeviceId: hub}}})
	return err
}

// DemotePeerHost implements transport.PeerZones.
func (t *Transport) DemotePeerHost(ctx context.Context, zone, hub string) error {
	err := t.peerOk(ctx, "demote_peer_host", &relayv1.Request{Op: &relayv1.Request_DemotePeerHost{
		DemotePeerHost: &relayv1.DemotePeerHost{Zone: zone, HubDeviceId: hub}}})
	return err
}

// AddPeerReader implements transport.PeerZones.
func (t *Transport) AddPeerReader(ctx context.Context, zone, phone string) error {
	err := t.peerOk(ctx, "add_peer_reader", &relayv1.Request{Op: &relayv1.Request_AddPeerReader{
		AddPeerReader: &relayv1.AddPeerReader{Zone: zone, PhoneDeviceId: phone}}})
	return err
}

// RemovePeerReader implements transport.PeerZones.
func (t *Transport) RemovePeerReader(ctx context.Context, zone, phone string) error {
	err := t.peerOk(ctx, "remove_peer_reader", &relayv1.Request{Op: &relayv1.Request_RemovePeerReader{
		RemovePeerReader: &relayv1.RemovePeerReader{Zone: zone, PhoneDeviceId: phone}}})
	return err
}

// DeletePeerZone implements transport.PeerZones.
func (t *Transport) DeletePeerZone(ctx context.Context, zone string) error {
	err := t.peerOk(ctx, "delete_peer_zone", &relayv1.Request{Op: &relayv1.Request_DeletePeerZone{
		DeletePeerZone: &relayv1.DeletePeerZone{Zone: zone}}})
	return err
}

// DeleteByTag implements transport.PeerZones; a tag transport.CheckTag
// refuses is refused before any I/O, and an answer without a
// delete_by_tag result is an error, never 0 removed.
func (t *Transport) DeleteByTag(ctx context.Context, zone, tag string) (int, error) {
	if err := transport.CheckTag(tag); err != nil {
		return 0, fmt.Errorf("relay: delete_by_tag: %w", err)
	}
	resp, err := t.peerDo(ctx, "delete_by_tag", &relayv1.Request{Op: &relayv1.Request_DeleteByTag{
		DeleteByTag: &relayv1.DeleteByTag{Zone: zone, Tag: tag}}})
	if err != nil {
		return 0, err
	}
	res := resp.GetDeleteByTag()
	if res == nil {
		return 0, fmt.Errorf("relay: delete_by_tag: answer without a result: %T", resp.GetResult())
	}
	return int(res.GetRemoved()), nil
}
