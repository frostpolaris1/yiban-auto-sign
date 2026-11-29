package assembly

import (
	"context"

	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// 账号域的组合根适配：设备读回。
//
// # 功能
// accountDeviceReader 把 provider 设备读回适配成账号用例的设备端口。
//
// # 归属
// 组合根适配，只此一处：app/account 不依赖 signing 类型；
// adapters 不得 import providers，故实现在组合根。
//
// # 口径
// 明文凭据只进 provider；返回值不含凭据，错误原样上抛由用例分类。

// accountDeviceReader 把 provider 的设备读回适配成账号用例的设备端口。
//
// 组合根适配：只做 provider 设备读回 → app/account 端口的形状转换。
// 适配只在此一处（同 workerCredentials 口径）：app/account 不依赖
// signing 类型；adapters 不得 import providers，故实现在组合根。
// provider 指针在装配时注入；六个请求链的会话缓存由 provider 自持。
// 注入的是交互面 gated provider：设备读回与认证同过急停/出口闸。
type accountDeviceReader struct {
	provider deviceStateReader
}

var _ appaccount.DeviceReader = accountDeviceReader{}

// DeviceState 读一次平台登记的设备字段。
// 明文凭据只进 provider；返回值不含凭据，错误原样上抛由用例分类。
func (r accountDeviceReader) DeviceState(ctx context.Context, accountID string, cred appaccount.SigningCredential) (appaccount.DeviceState, error) {
	state, err := r.provider.DeviceStateOf(ctx, accountID, contract.Credential{
		Phone:      cred.Phone,
		Password:   cred.Password,
		DeviceCode: cred.DeviceCode,
		PhoneModel: cred.PhoneModel,
	})
	if err != nil {
		return appaccount.DeviceState{}, err
	}
	return appaccount.DeviceState{
		Authorized: state.Authorized,
		Code:       state.Code,
		PhoneModel: state.PhoneModel,
	}, nil
}
