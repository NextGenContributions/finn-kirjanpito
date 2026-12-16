# Käännetty verovelvollisuus (Reverse charge)

Ulkomaisten ohjelmisto- ja pilvipalvelulaskujen käsittely on suomalaisten startup-yritysten **yleisin ALV-virhe**. Kun suomalainen osakeyhtiö ostaa palveluita ulkomaiselta toimittajalta — kuten AWS, GitHub, Google Workspace, OpenAI, Adobe tai ulkomainen alihankkija — laskussa on yleensä **0 % ALV** ja merkintä *Reverse charge* tai *Käännetty verovelvollisuus*. Tämä ei tarkoita, että osto jätetään pois ALV-ilmoitukselta.

## Miten käännetyn verovelvollisuuden osto kirjataan

EU:n palvelukaupan säännösten (ja arvonlisäverolain ulkomaisia palveluostoja koskevien pykälien) mukaan ostaja laskee ja ilmoittaa Suomen arvonlisäveron itse. ALV-rekisteröity Oy ilmoittaa samalla ALV-ilmoituksella 25,5 % veron **kahteen kohtaan**:

1. **Vero palveluostoista ulkomailta / muista EU-maista** (lisätään suoritettavaan veroon).
2. **Tilikauden vähennettävä vero** (lisätään sama määrä vähennettävään veroon, kun osto kohdistuu vähennykseen oikeuttavaan toimintaan).

Kun toiminta on täysin arvonlisäverollista, veron nettovaikutus kassaan on **0,00 €**, ja ulkomaiselle toimittajalle maksetaan vain veroton summa.

```text
Esimerkki: 100,00 € GitHub- / AWS-lasku (käännetty verovelvollisuus, 25,5 % = 25,50 €)
Debet   6100 Ohjelmistot ja pilvipalvelut   100,00 €
Debet   1918 Alv-saaminen                    25,50 €
Kredit  2800 Ostovelat                      100,00 €
Kredit  2960 Alv-velka                       25,50 €
```

Valitse **Tavaroiden yhteisöhankinta**, **Palveluostot EU:sta** tai **Palveluostot EU:n ulkopuolelta**. Anna suoritusperusteen päivänä voimassa oleva Suomen verokanta ja vähennettävä osuus. Loppuosa verosta lisätään kuluun.

ALV-ilmoituksella EU-tavaraostojen vero merkitään kohtaan **305** ja veroton arvo kohtaan **313**; EU-palveluostot kohtiin **306** ja **314**. EU:n ulkopuolelta ostettujen palvelujen vero lisätään kohtiin **301–303** verokannan mukaan, eikä verotonta arvoa ilmoiteta. Vähennettävä osa merkitään kohtaan **307**.

Jos yhtiö ei ole ALV-rekisterissä tai suorituspäivä on ALV-velvollisuuden ulkopuolella, ohjelma estää käännetyn verovelvollisuuden mukaisen oston. Tarkista velvoitteet kirjanpitäjältä. Älä kierrä varoitusta merkitsemällä ostoa verottomaksi tai ALV:n ulkopuoliseksi.

## EU-palvelumyynti yritysasiakkaille (0 %)

Kun ALV-rekisteröity suomalainen Oy myy palveluja toiseen EU-maahan ALV-velvolliselle yritykselle:

- Laskuta **0 % ALV** ja lisää laskuun pakollinen merkintä: *Käännetty verovelvollisuus / Reverse charge (ALV 44 §, Dir 2006/112/EC Art. 196)*.
- Merkitse laskuun sekä oma että ostajan voimassa oleva **EU-ALV-numero** (tarkista VIES-palvelusta).
- Myynnin veroton arvo ilmoitetaan ALV-ilmoituksen kohdassa **311** (tavarat) tai **312** (palvelut).
- Anna kuukausittain **ALV-yhteenvetoilmoitus** OmaVerossa viimeistään myyntikuukautta **seuraavan kuukauden 20. päivänä**.

## Lähteet

- [Arvonlisäverolaki 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Vero — Milloin ALV ilmoitetaan ja maksetaan](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/)
- [Vero — Arvonlisäveron ilmoitus- ja maksuohjeet](https://www.vero.fi/yritykset-ja-yhteisot/verot-ja-maksut/arvonlisaverotus/ilmoitus-ja-maksuohjeet/)
- [Tilitoimisto N.M — Bookkeeping in Finland 2026](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)
- [vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/)
