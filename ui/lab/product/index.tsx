import { createRoot } from 'react-dom/client'
import './product.css'
import { Shell } from './Shell'

const root = document.getElementById('root')
if (!root) throw new Error('#root not found')
createRoot(root).render(<Shell />)
