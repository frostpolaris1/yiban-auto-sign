// 仅反映浏览器报告的断网。联网不等于服务正常，接口错误仍由各表单处理。
import { useSyncExternalStore } from 'react'
import { Icon } from './Icon'

function listen(update: () => void) {
  window.addEventListener('offline', update)
  window.addEventListener('online', update)
  return () => {
    window.removeEventListener('offline', update)
    window.removeEventListener('online', update)
  }
}

export function useOnline() {
  return useSyncExternalStore(listen, () => navigator.onLine)
}

export function ConnectionNotice({ form = false }: { form?: boolean }) {
  const online = useOnline()
  if (online) return null
  return (
    <div className="app-offline" role="status">
      <Icon name="alertCircle" size={18} />
      <span><strong>网络已断开</strong>
        {form ? '请保持本页打开，联网后再提交。' : '页面信息可能不是最新的，请联网后再操作。'}
      </span>
    </div>
  )
}
