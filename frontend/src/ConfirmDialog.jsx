import { createContext, useContext, useLayoutEffect, useRef, useState } from 'react'
import { t } from './i18n.js'

const ConfirmContext = createContext(null)

export function useConfirm() {
  return useContext(ConfirmContext)
}

export function ConfirmProvider({ children }) {
  const [message, setMessage] = useState(null)
  const pending = useRef(null)

  const confirmAction = text => {
    if (pending.current) return Promise.resolve(false)
    return new Promise(resolve => {
      pending.current = resolve
      setMessage(text)
    })
  }

  const settle = confirmed => {
    const resolve = pending.current
    pending.current = null
    setMessage(null)
    resolve?.(confirmed)
  }

  return <ConfirmContext.Provider value={confirmAction}>
    {children}
    {message !== null && <ConfirmDialog message={message} settle={settle}/>}
  </ConfirmContext.Provider>
}

function ConfirmDialog({ message, settle }) {
  const dialog = useRef(null)
  const cancel = useRef(null)

  const close = confirmed => {
    dialog.current.close()
    settle(confirmed)
  }

  useLayoutEffect(() => {
    const element = dialog.current
    const dismiss = () => close(false)
    element.showModal()
    cancel.current.focus()
    window.addEventListener('popstate', dismiss)
    return () => {
      window.removeEventListener('popstate', dismiss)
      if (element.open) element.close()
    }
  }, [])

  return <dialog ref={dialog} className="modal confirm-dialog" aria-labelledby="confirm-title" aria-describedby="confirm-message"
    onCancel={event => { event.preventDefault(); close(false) }}>
    <div className="modal-title"><h2 id="confirm-title">{t("确认操作")}</h2></div>
    <p id="confirm-message" className="confirm-message">{message}</p>
    <div className="modal-actions">
      <button ref={cancel} type="button" className="secondary-button" onClick={() => close(false)}>{t("取消")}</button>
      <button type="button" className="primary-button" onClick={() => close(true)}>{t("确认")}</button>
    </div>
  </dialog>
}
