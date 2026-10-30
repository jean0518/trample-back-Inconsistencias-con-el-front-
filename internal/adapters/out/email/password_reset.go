package email

import (
	"context"

	"trample-back/internal/ports/out"
)

var _ out.PasswordResetMailer = (*Mailer)(nil)

func (m *Mailer) SendPasswordReset(ctx context.Context, to, name, resetURL string) error {
	v := m.base(name, "", 0)
	v.Title = "Restablece tu contraseña – Trample Store"
	v.Preheader = "Crea una contraseña nueva. El enlace dura 1 hora."
	v.Tag = "Contraseña"
	v.ButtonURL, v.ButtonLabel = resetURL, "Crear contraseña nueva"
	return m.render(ctx, to, v, passwordResetHTML, passwordResetText)
}

var passwordResetHTML = newHTML(tag(cPrimary) + `
<h1 style="` + sH1 + `">Restablece tu contraseña, {{.Name}}</h1>
<p style="` + sP + `">Recibimos una solicitud para cambiar la contraseña de tu cuenta en Trample Store. Usa el botón para crear una nueva.</p>
` + buttonHTML + `
` + panel(cPrimary, `El enlace vence en 1 hora y solo se puede usar una vez. Si no pediste este cambio, ignora este mensaje: tu contraseña actual sigue funcionando.`) + `
<p style="` + sSmall + `">Si el botón no funciona, copia y pega este enlace en tu navegador:<br><span style="color:` + cSoft + `;word-break:break-all">{{.ButtonURL}}</span></p>`)

var passwordResetText = newText(`Restablece tu contraseña, {{.Name}}

Recibimos una solicitud para cambiar la contraseña de tu cuenta en Trample Store. Crea una nueva aquí:

{{.ButtonURL}}

El enlace vence en 1 hora y solo se puede usar una vez. Si no pediste este cambio, ignora este mensaje: tu contraseña actual sigue funcionando.`)
