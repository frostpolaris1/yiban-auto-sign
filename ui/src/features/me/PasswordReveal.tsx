/** 用户端密码框的显隐按钮。始终保留可读名称，切换时焦点留在原按钮。 */
import { Icon } from '@/components/ui/Icon'

export function PasswordReveal({ label, visible, toggle }: {
  label: string
  visible: boolean
  toggle: () => void
}) {
  return (
    <button type="button" className="un-field__reveal un-reveal-password"
      aria-label={(visible ? '隐藏' : '显示') + label}
      aria-pressed={visible} onClick={toggle}>
      <Icon key={String(visible)} name={visible ? 'eyeOff' : 'eye'} size={18} />
    </button>
  )
}
