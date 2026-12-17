# Tuloverolaskelma

Suomalainen osakeyhtiö (**Oy**) maksaa yhteisöveroa **verotettavasta tulosta**, ei suoraan kirjanpidon voitosta. Sivu **Tilinpäätös → Tulovero** (`/year-end/<vuosi>/income-tax`) käy laskelman läpi vaihe vaiheelta, kirjaa tarkistetun tuloksen ja tekee verokirjauksen. Laskelma tukee **6B**-veroilmoitusta ja tilitoimiston tarkastusta. Se ei ole veroneuvontaa: Verohallinnon verotuspäätös ratkaisee.

## Vaiheet

1. **Kirjanpidon tulos ennen veroja** saadaan tuloslaskelmasta (rivi 9, ennen tilinpäätössiirtoja ja tuloveroja).
2. **Verotukselliset oikaisut.** Syötä kirjattu määrä jokaisesta erästä, jota verosäännöt käsittelevät toisin. Jokaisen luokan oikeuslähde on mainittu:
   - *Sakot, seuraamusmaksut ja muut sanktiot* ovat vähennyskelvottomia — [EVL 16 § 5 kohta](https://finlex.fi/fi/laki/ajantasa/1968/19680360). Yksityiset pysäköintivirhemaksut ja sopimussakot ovat tavallisia vähennyskelpoisia kuluja; älä lisää niitä takaisin.
   - *Veronlisäykset ja verojen viivekorot* eivät ole veronalaista tuloa eivätkä vähennyskelpoista menoa — [laki 1556/1995](https://finlex.fi/fi/laki/ajantasa/1995/19951556).
   - *Edustusmenoista* vain 50 % on vähennyskelpoista, joten puolet kirjatusta määrästä lisätään takaisin — [EVL 8 § 1 mom. 8 kohta](https://finlex.fi/fi/laki/ajantasa/1968/19680360).
   - *Korkovähennysrajoituksen mukaan vähennyskelvottomat korot* ja *aiemmin vähentämättömät nettokorkomenot, nyt vähennetään* — [EVL 18 a §](https://finlex.fi/fi/laki/ajantasa/1968/19680360). Rajoitus koskee vain yli 500 000 euron vuotuisia nettokorkomenoja.
   - *Saadut verovapaat osingot* vähennetään — [EVL 6 a §](https://finlex.fi/fi/laki/ajantasa/1968/19680360). Tarkista ensin poikkeukset.
   - *Muu lisäys / muu vähennys* ovat manuaalisia luokkia muille erille. Niihin tarvitaan selitys, josta käyvät ilmi syy ja oikeusperuste.
3. **Vahvistetut tappiot.** Aiempien vuosien vahvistetut elinkeinotoiminnan tappiot vähennetään automaattisesti vanhin ensin heti, kun verotettavaa tuloa syntyy ([TVL 119 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535)). Verovuoteen 2025 asti syntyneet tappiot voi vähentää 10 vuoden ajan, yhteisön tappiot verovuodesta 2026 alkaen 25 vuoden ajan ([Verohallinto](https://www.vero.fi/tietoa-verohallinnosta/uutishuone/verotuksen_muutoksia/yhteisoveroprosentti-alenee-ja-elinkeinotoiminnan-tappioiden-vahentamisaika-pitenee/)). Tappiovuoden kirjattu laskelma lisää tappionsa tähän. Syötä Verohallinnon vahvistamat tappiot, esimerkiksi ajalta ennen tämän sovelluksen käyttöä, ja veropäätöksen viite. Vahvistettu määrä korvaa vuodelle lasketun määrän. Jos yli puolet osakkeista on vaihtanut omistajaa tappiovuoden aikana tai sen jälkeen, tappiot voidaan menettää ([TVL 122 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535)); sovellus ei tarkista tätä.
4. **Verokanta ja vero.** Verokanta määräytyy **verovuoden** mukaan, eli sen kalenterivuoden, jonka aikana tilikausi päättyy. Se on **20 %** verovuosina 2014–2026 ja **18 %** verovuodesta 2027 ([TVL 124 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535); [Verohallinto](https://www.vero.fi/tietoa-verohallinnosta/uutishuone/verotuksen_muutoksia/yhteisoveroprosentti-alenee-ja-elinkeinotoiminnan-tappioiden-vahentamisaika-pitenee/)). Vero pyöristetään senttiin.
5. **Ennakot ja jäljellä oleva vero.** Kirjaa jokainen ennakkoveron maksu tilille `1765` (Dr 1765 / Cr 1910). Tilillä `9900` jo oleva saman vuoden tulovero lasketaan tämän vuoden veroksi. Erotus on maksettava jäännösvero tai palautus.

## Kirjaaminen ja verokirjaus

**Kirjaa laskelma ja verokirjaus** lukitsee täsmälleen tarkistamasi luvut. Jos jokin on muuttunut sivun avaamisen jälkeen, kirjaus estetään ja tarkistat uudet luvut. Kirjaus päivätään tilikauden viimeiselle päivälle tai valitsemallesi tilikauden päivälle:

| Tilanne | Kirjaus |
|---|---|
| Vero ylittää jo kuluksi kirjatun | Dr `9900` / Cr `1765` (ennakoiden verran) ja Cr `2940` loput |
| Veroa vähemmän kuin kuluksi kirjattu | Dr `1765` / Cr `9900` (saaminen) |
| Jo yhtä suuri | ei kirjausta; laskelma kirjataan silti |

Kirjaus on arvonlisäveroton, joten kuukausi, jonka ALV-ilmoitus on annettu, ei estä sitä. **Suljettu tilikausi** tai tehty **tilinpäätöskirjaus** estää: kirjaa vero ennen tilikauden päättämistä. Kirjattu laskelma on **Vero**-valmiustarkistuksen näyttö, ja se sisältyy tilinpäätöspakettiin ja koko kirjanpidon vientiin (`income_tax_workpapers.csv`). Jos kirjanpito muuttuu myöhemmin, tarkistus ei enää mene läpi. Korjaa kirjattu laskelma perumalla se perustellen; verokirjaus perutaan sen omalle päivälle. Myöhemmät vuodet, jotka käyttivät sen tappioita, on peruttava ensin, uusin ensin. Jokainen toimenpide tallentuu muutoslokiin.

## Vienti ja 6B

**Vie CSV (6B)** ja **Tulosta** sisältävät jokaisen vaiheen, oikaisut oikeuslähteineen, tappiotaulukon, kirjausrivit ja tarkistuslistan tilitoimistolle tai 6B-ilmoituksen valmisteluun. Kumpikaan ei merkitse 6B-ilmoitusta annetuksi. Anna 6B tilinpäätöksen kanssa OmaVerossa neljän kuukauden kuluessa tilikauden viimeisen kuukauden päättymisestä ja kirjaa ilmoittaminen sen jälkeen tilinpäätössivulla.

Samat säännöt koskevat avustajan työkaluja `income_tax_get`, `income_tax_preview`, `income_tax_adjustments` ja `income_tax_post`.
