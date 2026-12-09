//go:build darwin || linux

package cli

import "context"

type wakeOwnerReleaseAuthorization struct {
	Token    *wakeOwner
	Rollback bool
}

type authoritativeWakeStopCapability struct {
	Inspection wakeLockInspection
	Absent     bool
	stop       func(wakeOwnerReleaseAuthorization) error
	stopCtx    func(context.Context, wakeOwnerReleaseAuthorization) error
	close      func() error
}

type authoritativeWakeStopPreparer func(
	scope *wakeMutationScope,
	expected wakeLockInspection,
) (authoritativeWakeStopCapability, error)

func (capability *authoritativeWakeStopCapability) Stop(auth wakeOwnerReleaseAuthorization) error {
	return capability.StopContext(context.Background(), auth)
}

func (capability *authoritativeWakeStopCapability) StopContext(
	ctx context.Context,
	auth wakeOwnerReleaseAuthorization,
) error {
	if capability == nil || capability.Absent {
		return nil
	}
	if capability.stopCtx != nil {
		return capability.stopCtx(ctx, auth)
	}
	if capability.stop == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return capability.stop(auth)
}

func (capability *authoritativeWakeStopCapability) Close() error {
	if capability == nil || capability.close == nil {
		return nil
	}
	closeFn := capability.close
	capability.close = nil
	return closeFn()
}

var prepareAuthoritativeWakeStop = prepareAuthoritativeWakeStopPlatform
