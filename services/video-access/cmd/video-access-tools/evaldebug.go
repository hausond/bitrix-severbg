package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/workflow"
)

// printHouseDebug печатает адрес объекта из ЕГРН на уровне дома — населённый пункт,
// улица или микрорайон, номер дома, без квартиры и исходной строки, — и ближайший дом
// справочника. Квартира, правообладатели и текст выписки не выводятся и нигде не сохраняются.
func printHouseDebug(w io.Writer, dealID int64, row evalRow, dir *houses.Directory, maxDist int, resident []string) {
	printDecisionDebug(w, dealID, row, dir, maxDist, resident)
	a := row.egrn.Address
	if !row.egrn.AddressFound || a.House == "" {
		fmt.Fprintf(w, "#%d: адрес дома в ЕГРН не найден (причины: %s)\n", dealID, joinCodes(row))
		return
	}
	street := a.Street
	if street == "" {
		street = a.Microdistrict
	}
	a.Flat = ""
	_, res := dir.Find(a, maxDist)
	status := map[houses.Result]string{houses.Found: "дом в справочнике найден",
		houses.NotFound: "дома в справочнике нет", houses.Ambiguous: "подходит несколько домов", houses.CorpusUnknown: "корпус не определён"}[res]
	fmt.Fprintf(w, "#%d: ЕГРН: город %q, улица/мкр %q, дом %q; город в справочнике: %s; %s; ближайший дом: %s\n",
		dealID, a.City, street, a.House, yesNo(dir.ServesCity(a.City, maxDist)), status, nearestHouse(dir, a))
}

// printDecisionDebug — итоговый набор причин и маршрут по правилам рабочего цикла (без лицевого
// счёта, контакта и email), и есть ли в форме адрес дома (улица и номер).
func printDecisionDebug(w io.Writer, dealID int64, row evalRow, dir *houses.Directory, maxDist int, resident []string) {
	reasons := workflow.DecideDocs(row.result, row.dealAddress, row.result.EGRNAddress, row.egrn.Addresses, dir, maxDist)
	route := "жилец (письмо)"
	if !workflow.ResidentOnly(reasons, resident) {
		route = "сотрудник"
	}
	if len(reasons) == 0 {
		route = "—"
	}
	formHas := row.dealAddress.Street != "" && row.dealAddress.House != ""
	fmt.Fprintf(w, "#%d: адрес дома в форме: %s; причины: %s; маршрут: %s\n", dealID, yesNo(formHas), strings.Join(reasons, ", "), route)
}

func joinCodes(row evalRow) string {
	codes := row.result.Reasons
	if len(codes) == 0 {
		return "—"
	}
	return strings.Join(codes, "; ")
}

// debugHouses — режим --debug-house: сделки по одной, последовательно; на диск ничего не пишется.
func debugHouses(ctx context.Context, ev *evaluator, a *cli, picked []candidate, stdout io.Writer) error {
	dir, err := config.LoadHouses(a.cfg.Service.HousesFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, c := range picked {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := ev.evaluate(ctx, c)
		printHouseDebug(stdout, c.deal.ID, row, dir, ev.dc.AddressMaxDistance, a.cfg.Service.ReasonGroups.Resident)
	}
	return nil
}
