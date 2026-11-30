package email

import (
	"context"

	"trample-back/internal/domain/sale"
)

// SendPresaleAvailable avisa que los productos comprados en preventa ya están
// disponibles. El mensaje cambia según la entrega: envío a domicilio o recogida
// en tienda.
func (m *Mailer) SendPresaleAvailable(ctx context.Context, to, name string, s sale.Sale) error {
	v := m.orderView(name, s)
	v.PresaleLines = presaleOrderLines(s.ProductItems)
	v.Pickup = s.Fulfillment != sale.FulfillmentShipping
	v.TotalLabel = "Total pagado"
	v.Tag = "Preventa disponible"
	v.Title = "Tu preventa ya está disponible – " + v.Reference
	if v.Pickup {
		v.Preheader = "Los productos de preventa de tu pedido ya están en la tienda. Puedes recogerlos."
	} else {
		v.Preheader = "Los productos de preventa de tu pedido ya están disponibles. Los enviaremos a tu dirección."
	}
	v.ButtonURL, v.ButtonLabel = m.brand.siteURL("/cuenta"), "Ver mi pedido"
	return m.render(ctx, to, v, presaleAvailableHTML, presaleAvailableText)
}

// presaleOrderLines deja solo las líneas que el cliente compró como preventa.
func presaleOrderLines(items []sale.ProductItem) []orderLine {
	lines := make([]orderLine, 0, len(items))
	for _, it := range items {
		if !it.Presale {
			continue
		}
		lines = append(lines, orderLine{
			Name: it.Title, Quantity: it.Quantity,
			Subtotal: formatCOP(it.PriceCOP * int64(it.Quantity)),
		})
	}
	return lines
}

var presaleAvailableHTML = newHTML(tag(cPrimary) + `
<h1 style="` + sH1 + `">Tu preventa ya está disponible, {{.Name}}</h1>
<p style="` + sP + `">Los productos que compraste en preventa dentro del pedido <strong style="color:` + cText + `">{{.Reference}}</strong> ya llegaron a la tienda.</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:8px 0 20px">
{{range .PresaleLines}}<tr><td style="` + sTd + `">{{.Quantity}} × {{.Name}}</td><td align="right" style="` + sTd + `;white-space:nowrap">{{.Subtotal}}</td></tr>
{{end}}</table>
{{if .Pickup}}` + panel(cPrimary, `Puedes recogerlos en la tienda. Si ya pagaste, solo necesitas presentar el número de pedido <strong style="color:`+cText+`">{{.Reference}}</strong>.`) + `{{else}}` + panel(cPrimary, `Prepararemos el envío a la dirección registrada: {{.Delivery}}.`) + `{{end}}
<p style="` + sP + `">Gracias por confiar en Trample Store.</p>` + buttonHTML)

var presaleAvailableText = newText(`Tu preventa ya está disponible, {{.Name}}

Los productos que compraste en preventa dentro del pedido {{.Reference}} ya llegaron a la tienda.

{{range .PresaleLines}}- {{.Quantity}} x {{.Name}}: {{.Subtotal}}
{{end}}{{if .Pickup}}Puedes recogerlos en la tienda. Si ya pagaste, solo necesitas presentar el número de pedido {{.Reference}}.
{{else}}Prepararemos el envío a la dirección registrada: {{.Delivery}}.
{{end}}
Gracias por confiar en Trample Store.` + buttonText)
